package main

import (
	"errors"
	"sync"

	"github.com/CodeClarityCE/service-knowledge/src/utilities/tools"
	"github.com/uptrace/bun"
)

// importChunk is the most names handed to a registry importer at once: one of its batches,
// so at most one batch of registry documents is downloaded and held in memory.
const importChunk = 50

// importGate lets one chunk import at a time, so an analysis import and the daily refresh never overlap.
var importGate sync.Mutex

// bounded wraps an importer so it imports names in chunks, one chunk at a time across the follower.
// It returns the packages every chunk missed as one list, or the first chunk error that is not such a list.
func bounded(importList importer) importer {
	return func(db *bun.DB, names []string) error {
		var missed *tools.UnimportedPackages
		var failed error
		for start := 0; start < len(names); start += importChunk {
			importGate.Lock()
			err := importList(db, names[start:min(start+importChunk, len(names))])
			importGate.Unlock()
			if err == nil {
				continue
			}
			var chunkMissed *tools.UnimportedPackages
			if !errors.As(err, &chunkMissed) {
				if failed == nil {
					failed = err
				}
				continue
			}
			// The first chunk's list keeps its first cause and collects the later chunks' misses.
			if missed == nil {
				missed = chunkMissed
				missed.Total = len(names)
				continue
			}
			missed.NotFound = append(missed.NotFound, chunkMissed.NotFound...)
			missed.Failed = append(missed.Failed, chunkMissed.Failed...)
		}
		if failed != nil {
			return failed
		}
		if missed == nil {
			return nil
		}
		return missed.Err()
	}
}
