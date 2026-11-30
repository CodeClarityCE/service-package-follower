package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/CodeClarityCE/service-knowledge/src/utilities/tools"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
	"github.com/uptrace/bun"
)

func failing(err error) importer {
	return func(*bun.DB, []string) error { return err }
}

func succeeding(called *[]string) importer {
	return func(_ *bun.DB, names []string) error {
		*called = append(*called, names...)
		return nil
	}
}

// levelEntries returns the logged entries at level.
func levelEntries(hook *test.Hook, level logrus.Level) []*logrus.Entry {
	var found []*logrus.Entry
	for _, entry := range hook.AllEntries() {
		if entry.Level == level {
			found = append(found, entry)
		}
	}
	return found
}

func TestAFailedImportIsLoggedAsAnErrorWithTheAnalysis(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	analysis := uuid.New()
	importers := map[string]importer{
		"php": failing(errors.New("1 of 1 PHP packages were not imported, the first: permission denied for table package")),
	}

	importPackages(nil, importers, "php", []string{"monolog/monolog"}, analysis)

	logged := levelEntries(hook, logrus.ErrorLevel)
	if len(logged) != 1 {
		t.Fatalf("expected one error, got %v", hook.AllEntries())
	}
	if logged[0].Data["analysis_id"] != analysis.String() || logged[0].Data["language"] != "php" || logged[0].Data["packages"] != 1 {
		t.Errorf("error must name the analysis, language and package count: %v", logged[0].Data)
	}
	if err, _ := logged[0].Data[logrus.ErrorKey].(error); err == nil || err.Error() != "1 of 1 PHP packages were not imported, the first: permission denied for table package" {
		t.Errorf("error must carry the cause: %v", logged[0].Data)
	}
}

func TestAnEmptyLanguageImportsJavaScriptWithoutAnError(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	var imported []string
	importers := map[string]importer{"javascript": succeeding(&imported)}

	importPackages(nil, importers, "", []string{"ms"}, uuid.New())

	if len(imported) != 1 {
		t.Errorf("expected ms imported, got %v", imported)
	}
	for _, entry := range hook.AllEntries() {
		if entry.Level <= logrus.WarnLevel {
			t.Errorf("unexpected %s: %s", entry.Level, entry.Message)
		}
	}
}

func TestAnUnknownLanguageIsLoggedWithTheAnalysis(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	analysis := uuid.New()

	importPackages(nil, map[string]importer{}, "rust", []string{"serde"}, analysis)

	entry := hook.LastEntry()
	if entry == nil || entry.Level != logrus.WarnLevel || entry.Data["analysis_id"] != analysis.String() {
		t.Errorf("expected a warning naming the analysis, got %v", hook.AllEntries())
	}
}

func unimported(notFound, failed []string) error {
	u := &tools.UnimportedPackages{Language: "JavaScript", Total: len(notFound) + len(failed)}
	for _, name := range notFound {
		u.Add(name, fmt.Errorf("%w: %s", tools.ErrPackageNotFound, name))
	}
	for _, name := range failed {
		u.Add(name, errors.New("can't fetch package: 503 Service Unavailable"))
	}
	return u
}

func TestAPackageThatCouldNotBeFetchedFailsTheImport(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	importers := map[string]importer{"javascript": failing(unimported([]string{"@acme/private"}, []string{"ms"}))}

	reason := importPackages(nil, importers, "javascript", []string{"ms", "@acme/private"}, uuid.New())

	if !strings.Contains(reason, "ms") || !strings.Contains(reason, "1 of 2") {
		t.Errorf("reason %q must name the missed package and how many of how many", reason)
	}
	if strings.Contains(reason, "@acme/private") {
		t.Errorf("reason %q must not blame a package the registry does not have", reason)
	}
}

func TestPackagesTheRegistryDoesNotHaveDoNotFailTheImport(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	importers := map[string]importer{"javascript": failing(unimported([]string{"@acme/private"}, nil))}

	reason := importPackages(nil, importers, "javascript", []string{"@acme/private"}, uuid.New())

	if reason != "" {
		t.Errorf("got reason %q, want none", reason)
	}
	if len(levelEntries(hook, logrus.ErrorLevel)) != 0 || len(levelEntries(hook, logrus.WarnLevel)) != 1 {
		t.Errorf("expected one warning and no error, got %v", hook.AllEntries())
	}
}

func TestAnImportThatFailsAsAWholeFailsTheImport(t *testing.T) {
	hook := test.NewGlobal()
	defer hook.Reset()
	importers := map[string]importer{"php": failing(errors.New("connection refused"))}

	if reason := importPackages(nil, importers, "php", []string{"monolog/monolog"}, uuid.New()); reason == "" {
		t.Error("expected a failure reason")
	}
}
