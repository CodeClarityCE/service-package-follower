package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/CodeClarityCE/service-knowledge/src/utilities/tools"
	"github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
)

// refreshLockKey identifies the top-level version refresh among Postgres advisory locks.
const refreshLockKey int64 = 7236154902

// defaultRefreshInterval is how often the refresh runs when PACKAGE_REFRESH_INTERVAL is unset.
const defaultRefreshInterval = 24 * time.Hour

// refreshStartDelay lets the stack settle before a replica's first refresh.
const refreshStartDelay = time.Minute

// refreshInterval reads PACKAGE_REFRESH_INTERVAL as a Go duration; "0" or "off" turns the refresh off.
func refreshInterval() time.Duration {
	value := os.Getenv("PACKAGE_REFRESH_INTERVAL")
	if value == "" {
		return defaultRefreshInterval
	}
	if value == "0" || value == "off" {
		return 0
	}
	interval, err := time.ParseDuration(value)
	if err != nil || interval <= 0 {
		logrus.WithField("value", value).Warn("Ignoring an invalid PACKAGE_REFRESH_INTERVAL; refreshing daily")
		return defaultRefreshInterval
	}
	return interval
}

// nextRefresh is the next wall-clock multiple of the interval after now, in UTC,
// so every replica ticks at the same moment and the advisory lock lets one of them run.
func nextRefresh(now time.Time, interval time.Duration) time.Time {
	return now.UTC().Truncate(interval).Add(interval)
}

// scheduleRefresh runs the refresh after a short delay, then on each multiple of the interval, until ctx ends.
func scheduleRefresh(ctx context.Context, interval time.Duration, codeclarityDB, knowledgeDB *bun.DB) {
	if interval == 0 {
		logrus.Info("The top-level package version refresh is off")
		return
	}
	logrus.WithField("interval", interval.String()).Info("Scheduling the top-level package version refresh")
	timer := time.NewTimer(refreshStartDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runRefresh(ctx, codeclarityDB, knowledgeDB)
		timer.Reset(time.Until(nextRefresh(time.Now(), interval)))
	}
}

// runRefresh runs one refresh and logs, rather than propagates, whatever goes wrong.
func runRefresh(ctx context.Context, codeclarityDB, knowledgeDB *bun.DB) {
	defer func() {
		if r := recover(); r != nil {
			logrus.WithField("panic", fmt.Sprint(r)).Error("The top-level package version refresh panicked")
		}
	}()
	if err := refreshTopLevelVersions(ctx, codeclarityDB, knowledgeDB, registryImporters); err != nil {
		logrus.WithError(err).Error("The top-level package version refresh could not run")
	}
}

// sbomLanguages maps the SBOM plugins whose declared dependencies are refreshed to their importer's language.
var sbomLanguages = map[string]string{
	"js-sbom":  "javascript",
	"php-sbom": "php",
}

// topLevelDependenciesSQL lists, per SBOM plugin, every name the current analyses declare as a top-level dependency.
// A current analysis is a project's latest successful analysis of its default branch, as the API defines it.
const topLevelDependenciesSQL = `
WITH current_analysis AS (
	SELECT DISTINCT ON (a."projectId") a.id
	FROM analysis a
	JOIN project p ON p.id = a."projectId"
	WHERE a.vulnerability_instances_stored_on IS NOT NULL
		AND a.vulnerability_instances_have_results
		AND (p.default_branch = '' OR a.branch = p.default_branch)
	ORDER BY a."projectId", a.created_on DESC, a.id DESC
), workspace AS (
	SELECT r.plugin, ws.value->'start' AS start
	FROM current_analysis c
	JOIN result r ON r."analysisId" = c.id AND r.plugin IN (?)
	CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(r.result->'workspaces') = 'object'
		THEN r.result->'workspaces' ELSE '{}'::jsonb END) ws
)
SELECT DISTINCT w.plugin, dep->>'name' AS name
FROM workspace w
CROSS JOIN LATERAL jsonb_array_elements(
	(CASE WHEN jsonb_typeof(w.start->'dependencies') = 'array' THEN w.start->'dependencies' ELSE '[]'::jsonb END) ||
	(CASE WHEN jsonb_typeof(w.start->'dev_dependencies') = 'array' THEN w.start->'dev_dependencies' ELSE '[]'::jsonb END)
) dep
WHERE COALESCE(dep->>'name', '') <> ''
ORDER BY 1, 2`

// topLevelDependencies returns, per importer language, the declared top-level dependency names of every current analysis.
func topLevelDependencies(ctx context.Context, db bun.IDB) (map[string][]string, error) {
	plugins := make([]string, 0, len(sbomLanguages))
	for plugin := range sbomLanguages {
		plugins = append(plugins, plugin)
	}
	rows, err := db.QueryContext(ctx, topLevelDependenciesSQL, bun.List(plugins))
	if err != nil {
		return nil, fmt.Errorf("read top-level dependencies: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names := map[string][]string{}
	for rows.Next() {
		var plugin, name string
		if err := rows.Scan(&plugin, &name); err != nil {
			return nil, fmt.Errorf("read top-level dependencies: %w", err)
		}
		language := sbomLanguages[plugin]
		names[language] = append(names[language], name)
	}
	return names, rows.Err()
}

// refreshTopLevelVersions refetches the published versions of every declared top-level dependency.
// It does nothing while another replica runs it.
func refreshTopLevelVersions(ctx context.Context, codeclarityDB, knowledgeDB *bun.DB, importers map[string]importer) error {
	// An open transaction holds the lock, which survives pgbouncer's transaction pooling.
	tx, err := knowledgeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the refresh lock transaction: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			logrus.WithError(err).Warn("Releasing the top-level version refresh lock failed")
		}
	}()
	var acquired bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(?)", refreshLockKey).Scan(&acquired); err != nil {
		return fmt.Errorf("acquire the refresh lock: %w", err)
	}
	if !acquired {
		logrus.Info("Skipping the top-level version refresh: another replica is running it")
		return nil
	}

	names, err := topLevelDependencies(ctx, codeclarityDB)
	if err != nil {
		return err
	}
	for language, list := range names {
		if importList, ok := importers[language]; ok {
			refreshLanguage(knowledgeDB, importList, language, list)
		}
	}
	return nil
}

// refreshLanguage imports one language's names and logs what the registry could not give; it never fails.
func refreshLanguage(db *bun.DB, importList importer, language string, names []string) {
	logger := logrus.WithFields(logrus.Fields{"language": language, "packages": len(names)})
	logger.Info("Refreshing top-level package versions")
	err := importList(db, names)
	if err == nil {
		logger.Info("Top-level package versions refreshed")
		return
	}
	var unimported *tools.UnimportedPackages
	if errors.As(err, &unimported) {
		logger = logger.WithFields(logrus.Fields{"failed": len(unimported.Failed), "not_found": len(unimported.NotFound)})
	} else {
		logger = logger.WithField("failed", len(names))
	}
	logger.WithError(err).Warn("The top-level package version refresh missed some packages; their versions stay as last fetched")
}
