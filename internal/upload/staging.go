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
	dev     uint64
	ino     uint64
	size    int64
	mtime   int64
	mtimeNS int64
	ctimeNS int64
	hasID   bool
	hasTime bool
}

func captureFileIdentity(info fs.FileInfo) fileIdentity {
	id := fileIdentity{
		size:    info.Size(),
		mtime:   info.ModTime().Unix(),
		mtimeNS: info.ModTime().UnixNano(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		id.dev = uint64(st.Dev)
		id.ino = uint64(st.Ino)
		id.ctimeNS = int64(st.Ctim.Sec)*1e9 + int64(st.Ctim.Nsec)
		id.hasID = true
		id.hasTime = true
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

// matchesCore compares stable content/identity fields without ctime (used across rename/link operations
// which themselves update st_ctime on POSIX filesystems).
func (a fileIdentity) matchesCore(b fileIdentity) bool {
	if a.size != b.size || a.mtime != b.mtime {
		return false
	}
	if a.mtimeNS != 0 && b.mtimeNS != 0 && a.mtimeNS != b.mtimeNS {
		return false
	}
	if a.hasID && b.hasID {
		return a.dev == b.dev && a.ino == b.ino
	}
	return true
}

// matches compares full identity including high-precision mtime and ctime (catches in-place writes
// even when size and mtime are preserved or stay within the same second).
func (a fileIdentity) matches(b fileIdentity) bool {
	if !a.matchesCore(b) {
		return false
	}
	if a.hasTime && b.hasTime && a.ctimeNS != b.ctimeNS {
		return false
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
// ruleLocalDir/.ministrm-staging/. It returns:
//   - stagedPath: path to the hardlink snapshot ("" if falling back to direct read)
//   - preLinkID: identity captured before os.Link (for comparing against persisted DB rows)
//   - activeID: identity valid while the hardlink exists (ctime refreshed post-link)
//   - origInfo: fs.FileInfo of the file
//   - cleanup: removes the hardlink and returns (afterUnlinkID, unchanged) so callers can refresh DB ctime_ns.
func stageLocalSnapshot(ruleLocalDir, localPath string) (stagedPath string, preLinkID, activeID fileIdentity, origInfo fs.FileInfo, cleanup func() (fileIdentity, bool)) {
	cleanup = func() (fileIdentity, bool) { return fileIdentity{}, false }
	preLinkID, origInfo, err := statFileIdentity(localPath)
	if err != nil {
		return "", fileIdentity{}, fileIdentity{}, nil, cleanup
	}
	activeID = preLinkID
	if strings.TrimSpace(ruleLocalDir) == "" {
		return "", preLinkID, activeID, origInfo, cleanup
	}
	stageDir := filepath.Join(ruleLocalDir, stagingDirName)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "", preLinkID, activeID, origInfo, cleanup
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	ext := filepath.Ext(localPath)
	candidate := filepath.Join(stageDir, hex.EncodeToString(rnd[:])+ext)
	if err := os.Link(localPath, candidate); err != nil {
		// Cross-FS or filesystem without hardlink support — fall back to direct read + strict delete verification.
		return "", preLinkID, activeID, origInfo, cleanup
	}
	// Verify the linked file still matches core identity (guards against a race right at Link time).
	// os.Link updates st_ctime on the shared inode, so activeID adopts linkID.ctimeNS for subsequent checks.
	linkID, linkInfo, serr := statFileIdentity(candidate)
	if serr != nil || !preLinkID.matchesCore(linkID) {
		_ = os.Remove(candidate)
		return "", preLinkID, activeID, origInfo, cleanup
	}
	activeID = linkID
	origInfo = linkInfo
	return candidate, preLinkID, activeID, origInfo, func() (fileIdentity, bool) {
		beforeID, _, berr := statFileIdentity(localPath)
		unchangedBefore := berr == nil && activeID.matches(beforeID)
		_ = os.Remove(candidate)
		if !unchangedBefore {
			return fileIdentity{}, false
		}
		afterID, _, aerr := statFileIdentity(localPath)
		if aerr != nil || !activeID.matchesCore(afterID) {
			return fileIdentity{}, false
		}
		return afterID, true
	}
}

// removeOriginalIfUnchanged deletes localPath only if it still refers to the exact same file
// version captured before upload. It first checks full identity (including mtime_ns and ctime_ns),
// then quarantines via same-filesystem rename to eliminate the check-then-unlink TOCTOU window,
// verifies core identity on the quarantined path, and restores without clobbering if mismatched.
// Returns (removed, skippedBecauseChanged, err).
func removeOriginalIfUnchanged(localPath string, expected fileIdentity, ruleLocalDir ...string) (bool, bool, error) {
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
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	quarantineDir := filepath.Dir(localPath)
	quarantineName := ".ministrm-del-" + hex.EncodeToString(rnd[:])
	if len(ruleLocalDir) > 0 && strings.TrimSpace(ruleLocalDir[0]) != "" {
		stageDir := filepath.Join(ruleLocalDir[0], stagingDirName)
		if mkErr := os.MkdirAll(stageDir, 0o700); mkErr == nil {
			quarantineDir = stageDir
			quarantineName = "del-" + hex.EncodeToString(rnd[:])
		}
	}
	quarantinePath := filepath.Join(quarantineDir, quarantineName)
	if rerr := os.Rename(localPath, quarantinePath); rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return false, false, nil
		}
		// Cross-device rename or failure: refuse to delete rather than risking a wrong file.
		return false, false, rerr
	}
	qID, _, qerr := statFileIdentity(quarantinePath)
	if qerr != nil || !expected.matchesCore(qID) {
		// Restore safely without overwriting a newly created file at localPath.
		if lerr := os.Link(quarantinePath, localPath); lerr == nil {
			_ = os.Remove(quarantinePath)
		} else if !errors.Is(lerr, os.ErrExist) {
			_ = os.Rename(quarantinePath, localPath)
		}
		return false, true, nil
	}
	if rerr := os.Remove(quarantinePath); rerr != nil {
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
