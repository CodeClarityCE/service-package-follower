package main

import (
	"context"
	"testing"
	"time"

	"github.com/CodeClarityCE/utility-boilerplates/testdeps"
	codeclarity "github.com/CodeClarityCE/utility-types/codeclarity_db"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// analysisDB returns a scratch database with an analysis table.
func analysisDB(t *testing.T) *bun.DB {
	t.Helper()
	db := testdeps.Postgres(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS "uuid-ossp"`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewCreateTable().Model((*codeclarity.Analysis)(nil)).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

func insertAnalysis(t *testing.T, db *bun.DB, status codeclarity.AnalysisStatus, reason string) uuid.UUID {
	t.Helper()
	doc := &codeclarity.Analysis{Id: uuid.New(), Status: status, FailureReason: reason, Config: map[string]any{}}
	if _, err := db.NewInsert().Model(doc).Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	return doc.Id
}

func readAnalysis(t *testing.T, db *bun.DB, id uuid.UUID) *codeclarity.Analysis {
	t.Helper()
	doc := &codeclarity.Analysis{Id: id}
	if err := db.NewSelect().Model(doc).WherePK().Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestAFailedImportFailsTheAnalysisWithItsReason(t *testing.T) {
	db := analysisDB(t)
	id := insertAnalysis(t, db, codeclarity.UPDATING_DB, "")

	if err := markPackageImportDone(context.Background(), db, id, "javascript", time.Now(), "The package import could not fetch 1 of 1 javascript packages, the first: ms."); err != nil {
		t.Fatal(err)
	}

	doc := readAnalysis(t, db, id)
	if doc.Status != codeclarity.FAILURE || doc.FailureReason != "The package import could not fetch 1 of 1 javascript packages, the first: ms." {
		t.Errorf("got status %q and reason %q", doc.Status, doc.FailureReason)
	}
	if done, _ := doc.Config["package_imports_done"].(map[string]any); done["javascript"] == nil {
		t.Errorf("the import must still be recorded as done: %v", doc.Config)
	}
}

func TestAFailedImportKeepsAnEarlierReasonAndSparesAFinishedAnalysis(t *testing.T) {
	db := analysisDB(t)
	failed := insertAnalysis(t, db, codeclarity.FAILURE, "js-sbom failed: no lockfile")
	cancelled := insertAnalysis(t, db, codeclarity.CANCELLED, "")
	updating := insertAnalysis(t, db, codeclarity.UPDATING_DB, "An earlier reason.")

	for _, id := range []uuid.UUID{failed, cancelled, updating} {
		if err := markPackageImportDone(context.Background(), db, id, "php", time.Now(), "The php package import failed."); err != nil {
			t.Fatal(err)
		}
	}

	if doc := readAnalysis(t, db, failed); doc.FailureReason != "js-sbom failed: no lockfile" {
		t.Errorf("earlier reason replaced: %q", doc.FailureReason)
	}
	if doc := readAnalysis(t, db, cancelled); doc.Status != codeclarity.CANCELLED || doc.FailureReason != "" {
		t.Errorf("cancelled analysis changed: %q %q", doc.Status, doc.FailureReason)
	}
	if doc := readAnalysis(t, db, updating); doc.Status != codeclarity.FAILURE || doc.FailureReason != "An earlier reason." {
		t.Errorf("got status %q and reason %q, want failure keeping the earlier reason", doc.Status, doc.FailureReason)
	}
}

func TestASuccessfulImportResumesTheAnalysis(t *testing.T) {
	db := analysisDB(t)
	id := insertAnalysis(t, db, codeclarity.UPDATING_DB, "")

	if err := markPackageImportDone(context.Background(), db, id, "javascript", time.Now(), ""); err != nil {
		t.Fatal(err)
	}

	if doc := readAnalysis(t, db, id); doc.Status != codeclarity.ONGOING || doc.FailureReason != "" {
		t.Errorf("got status %q and reason %q", doc.Status, doc.FailureReason)
	}
}
