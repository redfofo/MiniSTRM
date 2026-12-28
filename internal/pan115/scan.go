package pan115

import (
	"context"
	"errors"
	"strings"
)

// DirMeta holds cached full path and ancestor chain metadata for a 115 folder.
type DirMeta struct {
	FolderID    string
	ParentID    string
	Name        string
	FullPath    string
	AncestorIDs []string
}

// DirCache persists resolved folder metadata across scans to avoid repeated get_info calls.
type DirCache interface {
	GetDir(ctx context.Context, folderID string) (DirMeta, bool)
	PutDirs(ctx context.Context, dirs []DirMeta) error
}

// FlatScanOptions configures WalkTreeFlat.
type FlatScanOptions struct {
	DirCache      DirCache
	ShouldInclude func(PanFile) bool
	OnProgress    func(phase string, done, total, cached int)
}

// WalkTree traverses all files and folders under rootID, yielding normalized PanFile records
// with relative paths and ancestor IDs populated (matching MiniSTRM's iter_metadata_tree semantics).
func (c *Client) WalkTree(ctx context.Context, rootID string, fn func(PanFile) error) error {
	type node struct {
		id        string
		prefix    string
		ancestors []string
	}
	queue := []node{{id: rootID, prefix: "", ancestors: nil}}
	first := true
	cooldown := c.listCooldown()
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !first && cooldown > 0 {
			if err := sleepCtx(ctx, cooldown); err != nil {
				return err
			}
		}
		first = false
		cur := queue[0]
		queue = queue[1:]

		items, err := c.ListAllFolder(ctx, cur.id)
		if err != nil {
			return err
		}
		for _, item := range items {
			relPath := item.Name
			if cur.prefix != "" {
				relPath = strings.TrimRight(cur.prefix, "/") + "/" + item.Name
			}
			anc := make([]string, len(cur.ancestors), len(cur.ancestors)+1)
			copy(anc, cur.ancestors)
			if item.ParentID != "" && item.ParentID != "0" {
				anc = append(anc, item.ParentID)
			}
			item.Path = relPath
			item.AncestorIDs = anc

			if item.IsDir {
				queue = append(queue, node{
					id:        item.FileID,
					prefix:    relPath,
					ancestors: anc,
				})
				continue
			}
			if err := fn(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// WalkTreeFlat recursively lists all non-directory files under rootID using flat penetration
// (cur=0, show_dir=0, limit=1150), resolves unique parent folder IDs via opts.DirCache / GetFile,
// and yields PanFile records with relative paths and full ancestor IDs matching WalkTree.
func (c *Client) WalkTreeFlat(ctx context.Context, rootID string, opts FlatScanOptions, fn func(PanFile) error) error {
	if rootID == "" {
		rootID = "0"
	}
	const pageSize = 1150
	listCooldown := c.listCooldown()
	seen := make(map[string]struct{})
	var files []PanFile
	offset := 0
	for pageNum := 0; ; pageNum++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if pageNum > 0 && listCooldown > 0 {
			if err := sleepCtx(ctx, listCooldown); err != nil {
				return err
			}
		}
		page, total, err := c.ListFilesFlat(ctx, rootID, offset, pageSize)
		if err != nil {
			return err
		}
		for _, item := range page {
			if item.IsDir || item.FileID == "" {
				continue
			}
			if _, dup := seen[item.FileID]; dup {
				continue
			}
			seen[item.FileID] = struct{}{}
			if opts.ShouldInclude != nil && !opts.ShouldInclude(item) {
				continue
			}
			files = append(files, item)
		}
		if opts.OnProgress != nil {
			opts.OnProgress("listing", offset+len(page), total, 0)
		}
		if len(page) == 0 || offset+len(page) >= total {
			break
		}
		offset += len(page)
	}

	// Collect unique parent folder IDs requiring path resolution.
	dirMap := make(map[string]DirMeta)
	missing := make([]string, 0)
	pidSeen := make(map[string]struct{})
	cachedHits := 0
	for _, f := range files {
		pid := f.ParentID
		if pid == "" || pid == "0" || pid == rootID {
			continue
		}
		if _, ok := pidSeen[pid]; ok {
			continue
		}
		pidSeen[pid] = struct{}{}
		if opts.DirCache != nil {
			if dm, ok := opts.DirCache.GetDir(ctx, pid); ok {
				dirMap[pid] = dm
				cachedHits++
				continue
			}
		}
		missing = append(missing, pid)
	}

	totalDirs := len(pidSeen)
	resolved := cachedHits
	infoCooldown := c.getInfoCooldown()
	if opts.OnProgress != nil && totalDirs > 0 {
		opts.OnProgress("resolving", resolved, totalDirs, cachedHits)
	}

	fetchAndCache := func(pid string, wait bool) (DirMeta, bool, error) {
		if wait && infoCooldown > 0 {
			if err := sleepCtx(ctx, infoCooldown); err != nil {
				return DirMeta{}, false, err
			}
		}
		info, err := c.GetFile(ctx, pid)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return DirMeta{}, false, nil
			}
			return DirMeta{}, false, err
		}
		entries := dirMetasFromGetFile(pid, *info)
		if len(entries) == 0 {
			return DirMeta{}, false, nil
		}
		for _, dm := range entries {
			dirMap[dm.FolderID] = dm
		}
		if opts.DirCache != nil {
			if err := opts.DirCache.PutDirs(ctx, entries); err != nil {
				return entries[len(entries)-1], true, err
			}
		}
		return entries[len(entries)-1], true, nil
	}

	for i, pid := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Skip if already populated as an ancestor of an earlier resolved folder.
		if _, ok := dirMap[pid]; ok {
			resolved++
			cachedHits++
			if opts.OnProgress != nil {
				opts.OnProgress("resolving", resolved, totalDirs, cachedHits)
			}
			continue
		}
		if _, _, err := fetchAndCache(pid, i > 0); err != nil {
			return err
		}
		resolved++
		if opts.OnProgress != nil {
			opts.OnProgress("resolving", resolved, totalDirs, cachedHits)
		}
	}

	// Emit files with relative paths and full ancestor IDs.
	for _, f := range files {
		if f.ParentID == "" || f.ParentID == "0" || f.ParentID == rootID {
			f.Path = f.Name
			if rootID != "" && rootID != "0" {
				f.AncestorIDs = []string{rootID}
			} else {
				f.AncestorIDs = nil
			}
			if err := fn(f); err != nil {
				return err
			}
			continue
		}
		dm, ok := dirMap[f.ParentID]
		if !ok {
			continue
		}
		relDir, inRoot := relativeDirForRoot(dm, rootID)
		if !inRoot {
			// Cache entry may be stale after a move into rootID; refresh once.
			refreshed, found, err := fetchAndCache(f.ParentID, true)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			dm = refreshed
			relDir, inRoot = relativeDirForRoot(dm, rootID)
			if !inRoot {
				continue
			}
		}
		if relDir != "" {
			f.Path = relDir + "/" + f.Name
		} else {
			f.Path = f.Name
		}
		anc := make([]string, len(dm.AncestorIDs))
		copy(anc, dm.AncestorIDs)
		f.AncestorIDs = anc
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}

func dirMetasFromGetFile(folderID string, info PanFile) []DirMeta {
	fullPath := strings.Trim(strings.ReplaceAll(info.Path, "\\", "/"), "/")
	if fullPath == "" {
		fullPath = info.Name
	}
	segs := strings.Split(fullPath, "/")
	anc := make([]string, 0, len(info.AncestorIDs)+1)
	for _, id := range info.AncestorIDs {
		if id != "" && id != "0" {
			anc = append(anc, id)
		}
	}
	// info.Path ends with info.Name; info.AncestorIDs excludes info.FileID itself.
	if folderID != "" && folderID != "0" {
		if len(anc) == 0 || anc[len(anc)-1] != folderID {
			anc = append(anc, folderID)
		}
	}
	var out []DirMeta
	if len(segs) == len(anc) {
		for i := range anc {
			parentID := "0"
			if i > 0 {
				parentID = anc[i-1]
			}
			subAnc := make([]string, i+1)
			copy(subAnc, anc[:i+1])
			out = append(out, DirMeta{
				FolderID:    anc[i],
				ParentID:    parentID,
				Name:        segs[i],
				FullPath:    strings.Join(segs[:i+1], "/"),
				AncestorIDs: subAnc,
			})
		}
		return out
	}
	parentID := info.ParentID
	if parentID == "" {
		if len(anc) > 1 {
			parentID = anc[len(anc)-2]
		} else {
			parentID = "0"
		}
	}
	out = append(out, DirMeta{
		FolderID:    folderID,
		ParentID:    parentID,
		Name:        info.Name,
		FullPath:    fullPath,
		AncestorIDs: anc,
	})
	return out
}

func relativeDirForRoot(dm DirMeta, rootID string) (string, bool) {
	full := strings.Trim(strings.ReplaceAll(dm.FullPath, "\\", "/"), "/")
	if rootID == "" || rootID == "0" {
		return full, true
	}
	idx := -1
	for i, id := range dm.AncestorIDs {
		if id == rootID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", false
	}
	if idx == len(dm.AncestorIDs)-1 {
		return "", true
	}
	segs := strings.Split(full, "/")
	if len(segs) == len(dm.AncestorIDs) {
		return strings.Join(segs[idx+1:], "/"), true
	}
	return full, true
}

// IsBelow reports whether item resides under any folder ID in roots.
func IsBelow(item PanFile, roots map[string]struct{}) bool {
	if _, ok := roots["0"]; ok {
		return true
	}
	if _, ok := roots[item.FileID]; ok {
		return true
	}
	if _, ok := roots[item.ParentID]; ok {
		return true
	}
	for _, id := range item.AncestorIDs {
		if _, ok := roots[id]; ok {
			return true
		}
	}
	return false
}
