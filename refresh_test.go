package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/CodeClarityCE/utility-boilerplates/testdeps"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
	"github.com/uptrace/bun"
)

// refreshDB returns a scratch database with the project, analysis and result columns the refresh reads.
func refreshDB(t *testing.T) *bun.DB {
	t.Helper()
	db := testdeps.Postgres(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE EXTENSION IF NOT EXISTS "uuid-ossp"`,
		`CREATE TABLE analysis (id uuid PRIMARY KEY, created_on timestamptz NOT NULL, branch varchar NOT NULL,
			"projectId" uuid, vulnerability_instances_stored_on timestamptz,
			vulnerability_instances_have_results boolean NOT NULL DEFAULT false)`,
		`CREATE TABLE project (id uuid PRIMARY KEY, default_branch varchar NOT NULL)`,
		`CREATE TABLE result (id uuid PRIMARY KEY DEFAULT uuid_generate_v4(), result jsonb NOT NULL,
			plugin varchar NOT NULL, "analysisId" uuid)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func insertProject(t *testing.T, db *bun.DB, defaultBranch string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := db.ExecContext(context.Background(), `INSERT INTO project (id, default_branch) VALUES (?, ?)`, id, defaultBranch); err != nil {
		t.Fatal(err)
	}
	return id
}

// seededAnalysis is an analysis of a project with its SBOM results.
type seededAnalysis struct {
	project    uuid.UUID
	branch     string
	createdOn  time.Time
	successful bool
	sboms      map[string]map[string]any // plugin -> result
}

func insertSeededAnalysis(t *testing.T, db *bun.DB, a seededAnalysis) {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	var storedOn *time.Time
	if a.successful {
		storedOn = &a.createdOn
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO analysis (id, created_on, branch, "projectId",
		vulnerability_instances_stored_on, vulnerability_instances_have_results)
		VALUES (?, ?, ?, ?, ?, ?)`,
		id, a.createdOn, a.branch, a.project, storedOn, a.successful); err != nil {
		t.Fatal(err)
	}
	for plugin, result := range a.sboms {
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO result (result, plugin, "analysisId") VALUES (?::jsonb, ?, ?)`, string(body), plugin, id); err != nil {
			t.Fatal(err)
		}
	}
}

// sbom builds an SBOM result whose workspaces declare the given prod and dev names, with transitive packages beside them.
func sbom(workspaces map[string][2][]string) map[string]any {
	out := map[string]any{}
	for name, declared := range workspaces {
		start := map[string]any{"dependencies": deps(declared[0]), "dev_dependencies": deps(declared[1])}
		out[name] = map[string]any{
			"start":        start,
			"dependencies": map[string]any{"transitive-only": map[string]any{"1.0.0": map[string]any{}}},
		}
	}
	return map[string]any{"workspaces": out, "analysis_info": map[string]any{}}
}

func deps(names []string) []map[string]string {
	list := []map[string]string{}
	for _, name := range names {
		list = append(list, map[string]string{"name": name, "version": "1.0.0", "constraint": "^1.0.0"})
	}
	return list
}

// recording returns importers that record, per language, the names they were asked for.
func recording(asked map[string][]string) map[string]importer {
	importers := map[string]importer{}
	for _, language := range []string{"javascript", "php"} {
		importers[language] = func(_ *bun.DB, names []string) error {
			asked[language] = append(asked[language], names...)
			return nil
		}
	}
	return importers
}

func sorted(names []string) []string {
	out := append([]string(nil), names...)
	sort.Strings(out)
	return out
}

func TestTheRefreshAsksForTheDeclaredTopLevelDependenciesOfCurrentAnalyses(t *testing.T) {
	db := refreshDB(t)
	now := time.Now()
	web := insertProject(t, db, "main")
	shop := insertProject(t, db, "")
	insertSeededAnalysis(t, db, seededAnalysis{
		project: web, branch: "main", createdOn: now.Add(-2 * time.Hour), successful: true,
		sboms: map[string]map[string]any{"js-sbom": sbom(map[string][2][]string{
			".":        {{"left-pad"}, {"jest"}},
			"apps/api": {{"express", "left-pad"}, {"eslint"}},
		})},
	})
	// Older, on another branch, or unsuccessful: none of these is the current analysis.
	insertSeededAnalysis(t, db, seededAnalysis{
		project: web, branch: "main", createdOn: now.Add(-48 * time.Hour), successful: true,
		sboms: map[string]map[string]any{"js-sbom": sbom(map[string][2][]string{".": {{"old-only"}, nil}})},
	})
	insertSeededAnalysis(t, db, seededAnalysis{
		project: web, branch: "feature", createdOn: now, successful: true,
		sboms: map[string]map[string]any{"js-sbom": sbom(map[string][2][]string{".": {{"feature-only"}, nil}})},
	})
	insertSeededAnalysis(t, db, seededAnalysis{
		project: web, branch: "main", createdOn: now, successful: false,
		sboms: map[string]map[string]any{"js-sbom": sbom(map[string][2][]string{".": {{"failed-only"}, nil}})},
	})
	insertSeededAnalysis(t, db, seededAnalysis{
		project: shop, branch: "upload", createdOn: now, successful: true,
		sboms: map[string]map[string]any{
			"php-sbom": sbom(map[string][2][]string{".": {{"monolog/monolog"}, {"phpunit/phpunit"}}}),
			"js-sbom":  sbom(map[string][2][]string{".": {{"vue"}, nil}}),
		},
	})

	asked := map[string][]string{}
	if err := refreshTopLevelVersions(context.Background(), db, db, recording(asked)); err != nil {
		t.Fatal(err)
	}

	want := map[string][]string{
		"javascript": {"eslint", "express", "jest", "left-pad", "vue"},
		"php":        {"monolog/monolog", "phpunit/phpunit"},
	}
	got := map[string][]string{}
	for language, names := range asked {
		got[language] = sorted(names)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
}

func TestASecondRefreshDoesNothingWhileOneIsRunning(t *testing.T) {
	db := refreshDB(t)
	project := insertProject(t, db, "main")
	insertSeededAnalysis(t, db, seededAnalysis{
		project: project, branch: "main", createdOn: time.Now(), successful: true,
		sboms: map[string]map[string]any{"js-sbom": sbom(map[string][2][]string{".": {{"left-pad"}, nil}})},
	})

	started := make(chan struct{})
	release := make(chan struct{})
	blocking := map[string]importer{"javascript": func(*bun.DB, []string) error {
		close(started)
		<-release
		return nil
	}}
	first := make(chan error, 1)
	go func() { first <- refreshTopLevelVersions(context.Background(), db, db, blocking) }()
	<-started

	asked := map[string][]string{}
	err := refreshTopLevelVersions(context.Background(), db, db, recording(asked))
	close(release)
	if err != nil {
		t.Errorf("the second run must end without error: %v", err)
	}
	if len(asked) != 0 {
		t.Errorf("the second run must not import anything, asked %v", asked)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}

	// Once the first run ends, the next one refreshes again.
	if err := refreshTopLevelVersions(context.Background(), db, db, recording(asked)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(asked["javascript"], []string{"left-pad"}) {
		t.Errorf("a later run must refresh, asked %v", asked)
	}
}

func TestAnUnreachableRegistryIsLoggedWithCountsAndTheRefreshEnds(t *testing.T) {
	db := refreshDB(t)
	project := insertProject(t, db, "main")
	insertSeededAnalysis(t, db, seededAnalysis{
		project: project, branch: "main", createdOn: time.Now(), successful: true,
		sboms: map[string]map[string]any{
			"js-sbom":  sbom(map[string][2][]string{".": {{"left-pad", "@acme/private"}, {"jest"}}}),
			"php-sbom": sbom(map[string][2][]string{".": {{"monolog/monolog"}, nil}}),
		},
	})
	hook := test.NewGlobal()
	defer hook.Reset()
	importers := map[string]importer{
		"javascript": failing(unimported([]string{"@acme/private"}, []string{"jest", "left-pad"})),
		"php":        failing(errors.New("dial tcp: lookup repo.packagist.org: no such host")),
	}

	if err := refreshTopLevelVersions(context.Background(), db, db, importers); err != nil {
		t.Fatalf("the refresh must end without error: %v", err)
	}

	byLanguage := map[string]*logrus.Entry{}
	for _, entry := range levelEntries(hook, logrus.WarnLevel) {
		if language, ok := entry.Data["language"].(string); ok {
			byLanguage[language] = entry
		}
	}
	js := byLanguage["javascript"]
	if js == nil || js.Data["packages"] != 3 || js.Data["failed"] != 2 || js.Data["not_found"] != 1 {
		t.Errorf("expected a javascript warning with 3 packages, 2 failed and 1 not found, got %v", hook.AllEntries())
	}
	php := byLanguage["php"]
	if php == nil || php.Data["packages"] != 1 || php.Data["failed"] != 1 {
		t.Errorf("expected a php warning with 1 package failed, got %v", hook.AllEntries())
	}
	if len(levelEntries(hook, logrus.ErrorLevel)) != 0 {
		t.Errorf("an unreachable registry is not an error of the refresh: %v", hook.AllEntries())
	}
}

func TestTheRefreshIntervalDefaultsToADayAndCanBeTurnedOff(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":      24 * time.Hour,
		"6h":    6 * time.Hour,
		"0":     0,
		"off":   0,
		"bogus": 24 * time.Hour,
		"-1h":   24 * time.Hour,
	} {
		t.Setenv("PACKAGE_REFRESH_INTERVAL", value)
		if got := refreshInterval(); got != want {
			t.Errorf("PACKAGE_REFRESH_INTERVAL=%q gives %v, want %v", value, got, want)
		}
	}
}

func TestRefreshTicksFallOnWallClockMultiplesOfTheIntervalInUTC(t *testing.T) {
	paris := time.FixedZone("CET", 3600)
	for _, c := range []struct {
		now      time.Time
		interval time.Duration
		want     time.Time
	}{
		{time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), 24 * time.Hour, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 24 * time.Hour, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 1, 0, 30, 0, 0, paris), 24 * time.Hour, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), 6 * time.Hour, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)},
	} {
		if got := nextRefresh(c.now, c.interval); !got.Equal(c.want) {
			t.Errorf("nextRefresh(%v, %v) = %v, want %v", c.now, c.interval, got, c.want)
		}
	}
}
