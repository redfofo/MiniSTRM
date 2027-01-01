package upload

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const stagingDirName = ".ministrm-staging"

type fileIdentity struct {
	dev   uint64
	ino   uint64
	size  int64
	mtime int64
	hasID bool
}

func captureFileIdentity(info fs.FileInfo) fileIdentity {
	id := fileIdentity{
		size:  info.Size(),
		mtime: info.ModTime().Unix(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		id.dev = uint64(st.Dev)
		id.ino = uint64(st.Ino)
		id.hasID = true
	}
	return id
}

func statFileIdentity(path string) (fileIdentity, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileIdentity{}, nil, err
	}
	return captureFileIdentity(info), info, nil
}

func (a fileIdentity) matches(b fileIdentity) bool {
	if a.size != b.size || a.mtime != b.mtime {
		return false
	}
	if a.hasID && b.hasID {
		return a.dev == b.dev && a.ino == b.ino
	}
	return true
}

func isStagingPath(path string) bool {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for _, p := range parts {
		if p == stagingDirName {
			return true
		}
	}
	return false
}

// stageLocalSnapshot tries to create a zero-copy hardlink snapshot of localPath inside
// ruleLocalDir/.ministrm-staging/. On success, callers upload from stagedPath and only
// remove localPath after verifying it still matches origID. If hardlinking is unsupported
// (e.g., cross-device or virtual FS), it returns stagedPath="" and callers upload localPath directly.
func stageLocalSnapshot(ruleLocalDir, localPath string) (stagedPath string, origID fileIdentity, origInfo fs.FileInfo, cleanup func()) {
	cleanup = func() {}
	origID, origInfo, err := statFileIdentity(localPath)
	if err != nil {
		return "", fileIdentity{}, nil, cleanup
	}
	if strings.TrimSpace(ruleLocalDir) == "" {
		return "", origID, origInfo, cleanup
	}
	stageDir := filepath.Join(ruleLocalDir, stagingDirName)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "", origID, origInfo, cleanup
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	ext := filepath.Ext(localPath)
	candidate := filepath.Join(stageDir, hex.EncodeToString(rnd[:])+ext)
	if err := os.Link(localPath, candidate); err != nil {
		// Cross-FS or filesystem without hardlink support — fall back to direct read + strict delete verification.
		return "", origID, origInfo, cleanup
	}
	// Verify the linked file still matches the original identity (guards against a race right at Link time).
	linkID, _, serr := statFileIdentity(candidate)
	if serr != nil || !origID.matches(linkID) {
		_ = os.Remove(candidate)
		return "", origID, origInfo, cleanup
	}
	return candidate, origID, origInfo, func() {
		_ = os.Remove(candidate)
	}
}

// removeOriginalIfUnchanged deletes localPath only if it still refers to the exact same file
// identity captured before upload. Returns (removed, skippedBecauseChanged, err).
func removeOriginalIfUnchanged(localPath string, expected fileIdentity) (bool, bool, error) {
	curID, _, err := statFileIdentity(localPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false, nil
		}
		return false, false, err
	}
	if !expected.matches(curID) {
		return false, true, nil
	}
	if rerr := os.Remove(localPath); rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return false, false, nil
		}
		return false, false, rerr
	}
	return true, false, nil
}

// cleanupStaleStaging removes orphaned hardlink snapshots left in ruleLocalDir/.ministrm-staging/
// after an abrupt crash (e.g. SIGKILL), and removes the staging directory if it becomes empty.
func cleanupStaleStaging(ruleLocalDir string) int {
	if strings.TrimSpace(ruleLocalDir) == "" {
		return 0
	}
	stageDir := filepath.Join(ruleLocalDir, stagingDirName)
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(stageDir, entry.Name())); err == nil {
			removed++
		}
	}
	// Remove empty staging dir so no clutter remains when idle.
	_ = os.Remove(stageDir)
	return removed
}
