package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// PruneOptions configures manual removal of rotated storage files.
type PruneOptions struct {
	Config    Options
	Category  string        // optional: "audit", "logs", "history"; empty = all rotatable categories
	OlderThan time.Duration // optional: > 0 removes only files older than Now()-OlderThan; 0 = all rotated files
	DryRun    bool
	Now       func() time.Time
}

// PruneFile describes one rotated file matched (and removed unless DryRun) by Prune.
type PruneFile struct {
	Category string    `json:"category"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"mod_time"`
}

// PruneResult summarizes the files removed (or to be removed) by Prune.
type PruneResult struct {
	Files      []PruneFile `json:"files"`
	TotalBytes int64       `json:"total_bytes"`
	DryRun     bool        `json:"dry_run"`
}

var rotatableCategories = []string{"audit", "logs", "history"}

// Prune removes old rotated files (.jsonl / .jsonl.gz) without touching active
// files or state/workers.pb.
func Prune(opts PruneOptions) (PruneResult, error) {
	res := PruneResult{DryRun: opts.DryRun}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	var targets []string
	if opts.Category != "" {
		switch opts.Category {
		case "audit", "logs", "history":
			targets = []string{opts.Category}
		case "state":
			return res, fmt.Errorf("category %q is not rotated and cannot be pruned", opts.Category)
		default:
			return res, fmt.Errorf("unknown category %q (known rotatable: audit, logs, history)", opts.Category)
		}
	} else {
		targets = rotatableCategories
	}

	if opts.Config.RequireMount {
		if !exists(filepath.Join(opts.Config.DataDir, MarkerFile)) {
			return res, fmt.Errorf("%s has no %s marker (drive not mounted)", opts.Config.DataDir, MarkerFile)
		}
		same, err := SameDeviceAsRoot(opts.Config.DataDir)
		if err != nil {
			return res, fmt.Errorf("check mount %s: %w", opts.Config.DataDir, err)
		}
		if !same {
			// OK: on separate device
		} else {
			return res, fmt.Errorf("%s is on the root filesystem (drive not mounted)", opts.Config.DataDir)
		}
	}

	cutoff := now()
	for _, catName := range targets {
		catCfg, ok := opts.Config.Categories[catName]
		if !ok || catCfg.Path == "" {
			continue
		}
		files, err := rotatedFiles(catCfg.Path, catName)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return res, fmt.Errorf("list %s: %w", catName, err)
		}
		for _, f := range files {
			if opts.OlderThan > 0 && cutoff.Sub(f.modTime) < opts.OlderThan {
				continue
			}
			if !opts.DryRun {
				if err := os.Remove(f.path); err != nil {
					return res, fmt.Errorf("remove %s: %w", f.path, err)
				}
			}
			res.Files = append(res.Files, PruneFile{
				Category: catName,
				Path:     f.path,
				Size:     f.size,
				ModTime:  f.modTime,
			})
			res.TotalBytes += f.size
		}
	}
	return res, nil
}
