package kb

import (
	"crypto/rand"
	"path/filepath"
)

type replaySummaryIntent struct {
	BeforeHash       string `json:"before_hash,omitempty"`
	BeforeGeneration string `json:"before_generation,omitempty"`
	TargetHash       string `json:"target_hash"`
}

func (s *Store) summaryGenerationPath(kind, id string) string {
	return filepath.Join(s.Dir, opReplayDir, "summary-generations", opIDReceiptSum(kind+"/"+id))
}

func (s *Store) beginUnkeyedSummaryWrite(kind, id string) error {
	return archiveWrite(s.summaryGenerationPath(kind, id), []byte("write:"+rand.Text()))
}

func (s *Store) reserveReplaySummary(kind, id string, edit replayMetadataEdit, old, next []byte, exists bool) (bool, error) {
	receipt := edit.receipt
	if receipt == nil {
		return false, ErrReplayCorruptReceipt
	}
	currentHash := ""
	if exists {
		currentHash = evidenceHash(old)
	}
	targetHash := evidenceHash(next)
	intent := receipt.Summary
	if intent != nil && intent.TargetHash != targetHash {
		return false, ErrReplayCorruptReceipt
	}
	if receipt.Version == opReplayVersionWithBindings {
		if exists && currentHash != targetHash {
			return false, nil
		}
		intent = nil
	}

	path := s.summaryGenerationPath(kind, id)
	generationBytes, _, err := readRegularFileStrict(path)
	if err != nil {
		return false, err
	}
	generation := string(generationBytes)
	ownGeneration := "op:" + opIDReceiptSum(edit.opID)
	if intent == nil {
		intent = &replaySummaryIntent{BeforeHash: currentHash, BeforeGeneration: generation, TargetHash: targetHash}
		receipt.Version, receipt.Summary = opReplayVersion, intent
		if err := saveOpReplay(s.replayPath(edit.opID), *receipt); err != nil {
			return false, err
		}
	}
	if generation == ownGeneration {
		return currentHash == intent.BeforeHash || currentHash == targetHash, nil
	}
	if generation != intent.BeforeGeneration || currentHash != intent.BeforeHash {
		return false, nil
	}
	return true, archiveWrite(path, []byte(ownGeneration))
}
