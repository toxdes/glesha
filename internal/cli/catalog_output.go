package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"glesha/internal/backup"
	"glesha/internal/logger"
)

type CatalogSyncOutcome string

const (
	CatalogSyncUpdated  CatalogSyncOutcome = "updated"
	CatalogSyncUpToDate CatalogSyncOutcome = "up_to_date"
)

func (v CatalogSyncOutcome) String() string { return string(v) }

func ParseCatalogSyncOutcome(value string) (CatalogSyncOutcome, error) {
	v := CatalogSyncOutcome(value)
	switch v {
	case CatalogSyncUpdated, CatalogSyncUpToDate:
		return v, nil
	default:
		return "", fmt.Errorf("cli: unknown catalog sync result %q", value)
	}
}

type catalogSyncSummary struct {
	Checked               int `json:"checked"`
	Updated               int `json:"updated"`
	UpToDate              int `json:"up_to_date"`
	Locked                int `json:"locked"`
	Skipped               int `json:"skipped"`
	Failed                int `json:"failed"`
	RegistryCopiesUpdated int `json:"registry_copies_updated"`
	localOnly             int
	outOfScope            int
	deleting              int
}

// catalogSyncRun is the state of a running catalog sync; other commands leave it zero.
type catalogSyncRun struct {
	progress        *logger.Progress
	checking        bool
	cacheUpdated    bool
	replicasUpdated int
}

func (r *runtime) beginCatalogCheck() error {
	var err error
	r.catalogSync.progress, err = r.startActivity("Checking remote catalogs")
	r.catalogSync.checking = err == nil
	return err
}

func (r *runtime) finishCatalogCheck() {
	r.catalogSync.progress.Stop()
	r.catalogSync.progress = nil
	r.catalogSync.checking = false
}

func (r *runtime) localCatalogRevision() (string, error) {
	if _, err := os.Stat(filepath.Join(r.service.Directory, "catalog.db")); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	c, err := r.service.Catalog(r.ctx)
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.GetMeta(r.ctx, "remote_revision")
}

func (r *runtime) emitCatalogResult(state backup.CatalogState, updated, locked bool, summary *catalogSyncSummary) error {
	result := CatalogSyncUpToDate
	summary.Checked++
	if updated {
		result = CatalogSyncUpdated
		summary.Updated++
	} else {
		summary.UpToDate++
	}
	if locked {
		summary.Locked++
	}
	if !r.env.jsonOutput() && !updated {
		return nil
	}
	name := r.service.Set.Name
	if name == "" {
		name = r.service.Set.ID
	}
	if !r.env.jsonOutput() && summary.Updated == 1 {
		if err := r.result(fmt.Sprintf("%-36s  %s", "SET", "RESULT")); err != nil {
			return err
		}
	}
	text := fmt.Sprintf("%-36s  UPDATED", logger.Value(name))
	if locked {
		text += " (locked)"
	}
	return r.emit("catalog_state", catalogSyncResult{Set: r.service.Set.ID, State: state, Result: result, Locked: locked}, text)
}

func (r *runtime) emitCatalogSummary(summary catalogSyncSummary) error {
	r.finishCatalogCheck()
	summary.RegistryCopiesUpdated = r.catalogSync.replicasUpdated
	var counts []string
	add := func(n int, label string) {
		if n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", n, label))
		}
	}
	add(summary.Updated, "updated")
	add(summary.UpToDate, "up to date")
	add(summary.Locked, "locked")
	add(summary.Failed, "failed")
	if summary.Skipped > 0 {
		var reasons []string
		if summary.localOnly > 0 {
			reasons = append(reasons, fmt.Sprintf("%d local-only", summary.localOnly))
		}
		if summary.outOfScope > 0 {
			reasons = append(reasons, fmt.Sprintf("%d outside selection", summary.outOfScope))
		}
		if summary.deleting > 0 {
			reasons = append(reasons, fmt.Sprintf("%d being deleted", summary.deleting))
		}
		skipped := fmt.Sprintf("%d skipped", summary.Skipped)
		if len(reasons) > 0 {
			skipped += " (" + strings.Join(reasons, ", ") + ")"
		}
		counts = append(counts, skipped)
	}
	add(summary.RegistryCopiesUpdated, "registry copies updated")
	level := logger.INFO
	if summary.Failed > 0 {
		level = logger.ERROR
	}
	text := "No catalogs found in the selected buckets."
	if len(counts) > 0 {
		text = "Catalogs: " + strings.Join(counts, ", ") + "."
	}
	if summary.Locked > 0 {
		if err := r.hint("Open a cached catalog: glesha catalog unlock SET"); err != nil {
			return err
		}
	}
	return r.emitAtLevel("catalog_sync_summary", summary, text, level)
}
