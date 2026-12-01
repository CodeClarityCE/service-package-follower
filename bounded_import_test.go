package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CodeClarityCE/service-knowledge/src/utilities/tools"
	"github.com/uptrace/bun"
)

func packageNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("pkg-%03d", i)
	}
	return names
}

func TestImportsRunInChunksOneAtATimeAcrossCallers(t *testing.T) {
	var mu sync.Mutex
	var imported []string
	var running, overlapped atomic.Int32
	largest := 0
	slow := func(_ *bun.DB, names []string) error {
		if running.Add(1) > 1 {
			overlapped.Store(1)
		}
		defer running.Add(-1)
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		largest = max(largest, len(names))
		imported = append(imported, names...)
		return nil
	}
	analysisImport, refresh := bounded(slow), bounded(slow)

	var wg sync.WaitGroup
	for _, run := range []importer{analysisImport, refresh} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := run(nil, packageNames(3*importChunk+7)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if largest > importChunk {
		t.Errorf("an importer got %d names at once, want at most %d", largest, importChunk)
	}
	if overlapped.Load() != 0 {
		t.Error("two imports ran at once; each holds every package it downloads in memory")
	}
	if len(imported) != 2*(3*importChunk+7) {
		t.Errorf("imported %d names, want every name of both callers", len(imported))
	}
}

func TestChunkFailuresAddUpOverTheWholeImport(t *testing.T) {
	names := packageNames(2*importChunk + 1) // 101 names in three chunks
	notFound, failed := names[0], names[2*importChunk]
	run := bounded(func(_ *bun.DB, chunk []string) error {
		u := &tools.UnimportedPackages{Language: "JavaScript", Total: len(chunk)}
		for _, name := range chunk {
			switch name {
			case notFound:
				u.Add(name, fmt.Errorf("%w: %s", tools.ErrPackageNotFound, name))
			case failed:
				u.Add(name, errors.New("can't fetch package: 503 Service Unavailable"))
			}
		}
		return u.Err()
	})

	var unimported *tools.UnimportedPackages
	if err := run(nil, names); !errors.As(err, &unimported) {
		t.Fatalf("got %v, want the packages no chunk could import", err)
	}
	if unimported.Total != len(names) || strings.Join(unimported.NotFound, ",") != notFound || strings.Join(unimported.Failed, ",") != failed {
		t.Errorf("got total %d, not found %v, failed %v", unimported.Total, unimported.NotFound, unimported.Failed)
	}
	if !strings.Contains(unimported.Error(), "2 of 101") || !strings.Contains(unimported.Error(), "package not found") {
		t.Errorf("error %q must count the whole import and carry the first cause", unimported)
	}
}

func TestAChunkThatFailsAsAWholeFailsTheImportAndTheRestStillRun(t *testing.T) {
	calls := 0
	run := bounded(func(_ *bun.DB, chunk []string) error {
		calls++
		if calls == 1 {
			return errors.New("connection refused")
		}
		return nil
	})

	err := run(nil, packageNames(importChunk+1))

	var unimported *tools.UnimportedPackages
	if err == nil || errors.As(err, &unimported) || err.Error() != "connection refused" {
		t.Errorf("got %v, want the whole-import failure", err)
	}
	if calls != 2 {
		t.Errorf("ran %d chunks, want 2", calls)
	}
}

func TestAnEmptyImportCallsNoImporter(t *testing.T) {
	run := bounded(func(*bun.DB, []string) error {
		t.Error("called with no names")
		return nil
	})
	if err := run(nil, nil); err != nil {
		t.Fatal(err)
	}
}
