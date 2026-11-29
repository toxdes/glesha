package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"glesha/internal/archive"
	"glesha/internal/backup"
	"glesha/internal/cloud"
	"glesha/internal/database/model"
	"glesha/internal/fsutil"
	"glesha/internal/logger"
)

func create(r *runtime, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("cli: create requires a set name and source paths; see glesha help create")
	}
	roots, err := archive.Roots(args[1:])
	if err != nil {
		return err
	}
	set, err := backup.NewSet(args[0], roots, r.config)
	if err != nil {
		return err
	}
	set.Chunked = r.env.Chunked
	if r.env.SpoolMax != "" {
		if !set.Chunked {
			return fmt.Errorf("cli: --spool-max requires --chunked")
		}
		set.SpoolMax, err = backup.ParseSpoolSize(r.env.SpoolMax)
		if err != nil {
			return err
		}
		if set.SpoolMax < backup.MinimumSpoolMax {
			return fmt.Errorf("cli: spool requires at least 2MiB")
		}
	}
	set.To, err = r.remoteIDs(r.env.To)
	if err != nil {
		return err
	}
	set.CatalogTo, err = r.catalogDestination(set.To)
	if err != nil {
		return err
	}
	if r.env.StorageClass != "" {
		if err = backup.ValidateClass(r.env.StorageClass); err != nil {
			return err
		}
		set.Class = r.env.StorageClass
	}
	if r.env.IncrementalStorageClass != "" {
		if err = backup.ValidateClass(r.env.IncrementalStorageClass); err != nil {
			return err
		}
		set.IncrementalClass = r.env.IncrementalStorageClass
	}
	if set.CatalogTo != "" && set.CatalogTo != "local" {
		if err = r.discoverState(nil); err != nil {
			return err
		}
	}
	if existing, err := r.registry.Set(r.ctx, set.Name); err == nil && existing.Trash != nil {
		return fmt.Errorf("cli: set %s is in trash; run glesha undelete %s or glesha delete --now %s", set.Name, set.Name, set.Name)
	}
	if err = r.registry.Create(r.ctx, set); err != nil {
		return fmt.Errorf("cli: set already exists or cannot be registered: %w", err)
	}
	if err = r.openSet(set.ID); err != nil {
		return err
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	defer func() { wipe(r.service.CatalogPassword) }()
	if err = r.service.RecordResult(r.ctx, "create", nil); err != nil {
		return err
	}
	if err = r.publishState(); err != nil {
		return err
	}
	return r.emit("set", set, fmt.Sprintf("Created %q.", set.Name))
}

func (r *runtime) catalogDestination(to []string) (string, error) {
	if r.env.CatalogTo == "local" {
		return "local", nil
	}
	if r.env.CatalogTo != "" {
		ids, err := r.remoteIDs([]string{r.env.CatalogTo})
		if err != nil {
			return "", err
		}
		return ids[0], nil
	}
	if len(to) > 0 {
		return to[0], nil
	}
	return "", nil
}

func configure(r *runtime, args []string) error {
	unlock, err := requireSet(r, args)
	if err != nil {
		return err
	}
	defer unlock()
	s := r.service
	defer func() { wipe(s.CatalogPassword) }()
	if err = r.prepareMutation(); err != nil {
		return err
	}
	previous := s.Set
	if err = configureSpool(r, s); err != nil {
		return err
	}
	if s.Pending() {
		return fmt.Errorf("%w: finish pending work before configuring", backup.ErrPending)
	}
	roots, err := rootMappings(r.env.Root)
	if err != nil {
		return err
	}
	if err = configureDestinations(r, s); err != nil {
		return err
	}
	if err = configureOptions(r, s); err != nil {
		return err
	}
	if err = checkBaseline(r, s); err != nil {
		return err
	}
	if len(roots) > 0 {
		if err = s.BindRoots(r.ctx, roots); err != nil {
			return err
		}
	}
	if err = r.registry.Save(r.ctx, s.Set); err != nil {
		return err
	}
	if r.env.Baseline != "" {
		if err = s.SetBaseline(r.ctx, r.env.Baseline); err != nil {
			return err
		}
	}
	if err = s.SaveConfiguration(r.ctx, previous); err != nil {
		return err
	}
	if err = r.publishState(); err != nil {
		return err
	}
	fields, err := changedFields(previous, s.Set)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("No configuration changes for %q.", s.Set.Name)
	if len(fields) > 0 {
		text = fmt.Sprintf("Updated %s of %q.", strings.Join(fields, ", "), s.Set.Name)
	}
	return r.emit("set", s.Set, text)
}

func configureSpool(r *runtime, s *backup.Service) error {
	if r.env.given("chunked") {
		s.Set.Chunked = r.env.Chunked
	}
	if r.env.SpoolMax != "" {
		if !s.Set.Chunked {
			return fmt.Errorf("cli: --spool-max requires --chunked")
		}
		size, err := backup.ParseSpoolSize(r.env.SpoolMax)
		if err != nil {
			return err
		}
		if size < backup.MinimumSpoolMax {
			return fmt.Errorf("cli: spool requires at least 2MiB")
		}
		s.Set.SpoolMax = size
	}
	return nil
}

func configureDestinations(r *runtime, s *backup.Service) error {
	if len(r.env.To) > 0 {
		ids, err := r.remoteIDs(r.env.To)
		if err != nil {
			return err
		}
		if s.Set.Authority != "" && (len(ids) != 1 || ids[0] != s.Set.Authority) {
			return fmt.Errorf("cli: incremental set destination changes require move")
		}
		s.Set.To = ids
	}
	if r.env.CatalogTo != "" {
		target, err := r.catalogDestination(s.Set.To)
		if err != nil {
			return err
		}
		if target != s.Set.CatalogTo {
			c, err := s.Catalog(r.ctx)
			if err != nil {
				return err
			}
			revision, err := c.GetMeta(r.ctx, "remote_revision")
			c.Close()
			if err != nil {
				return err
			}
			if revision != "" {
				return fmt.Errorf("cli: changing a published catalog remote requires move")
			}
		}
		s.Set.CatalogTo = target
	}
	return nil
}

func configureOptions(r *runtime, s *backup.Service) error {
	var err error
	if r.env.Compression != "" {
		s.Set.Compression = r.env.Compression
	}
	if r.env.CompressionLevel > 0 {
		s.Set.Level = r.env.CompressionLevel
	}
	if r.env.Prefix != "" {
		s.Set.Prefix = r.env.Prefix
	}
	if r.env.StorageClass != "" {
		if err = backup.ValidateClass(r.env.StorageClass); err != nil {
			return err
		}
		s.Set.Class = r.env.StorageClass
	}
	if r.env.IncrementalStorageClass != "" {
		if err = backup.ValidateClass(r.env.IncrementalStorageClass); err != nil {
			return err
		}
		s.Set.IncrementalClass = r.env.IncrementalStorageClass
	}
	return nil
}

func checkBaseline(r *runtime, s *backup.Service) error {
	if r.env.Baseline != "" {
		c, err := s.Catalog(r.ctx)
		if err != nil {
			return err
		}
		v, err := backup.Resolve(r.ctx, c, r.env.Baseline)
		c.Close()
		if err != nil {
			return err
		}
		if v.Status != model.STATUS_COMPLETED {
			return fmt.Errorf("cli: baseline is not completed")
		}
	}
	return nil
}

func rootMappings(values mappings) ([]model.Root, error) {
	out := []model.Root{}
	for name, p := range values {
		if strings.Contains(name, "/") {
			return nil, fmt.Errorf("cli: root name must be a basename")
		}
		if _, err := archive.SafeName(name); err != nil {
			return nil, err
		}
		expanded, err := fsutil.Expand(p)
		if err != nil {
			return nil, err
		}
		expanded, err = filepath.Abs(expanded)
		if err != nil {
			return nil, err
		}
		if actual, err := filepath.EvalSymlinks(expanded); err == nil {
			expanded = actual
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		out = append(out, model.Root{Name: name, Path: expanded})
	}
	return out, nil
}

func run(r *runtime, args []string) error {
	unlock, err := requireSet(r, args)
	if err != nil {
		return err
	}
	defer unlock()
	s := r.service
	defer func() { wipe(s.CatalogPassword) }()
	if err = r.prepareMutation(); err != nil {
		return err
	}
	chunked := s.Set.Chunked
	if r.env.given("chunked") {
		chunked = r.env.Chunked
	}
	if chunked && (r.env.KeepArchive || r.env.Output != "" || r.env.ArchiveMode == "memory") {
		return fmt.Errorf("cli: --chunked cannot use --keep-archive, --output or memory archive mode")
	}
	spool, err := parseSpool(r, s, chunked)
	if err != nil {
		return err
	}
	to, err := prepareRemotes(r, s)
	if err != nil {
		return err
	}
	if err = r.syncStores(); err != nil {
		return err
	}
	if err = r.catalogSecret(true); err != nil {
		return err
	}
	defer wipe(s.CatalogPassword)
	var pw []byte
	needsArchive, err := s.NeedsArchive(r.ctx)
	if err != nil {
		return err
	}
	if needsArchive {
		pw, err = password(r.ctx, r.env.PassphraseFile, "Archive passphrase", true)
		if err != nil {
			return err
		}
		defer wipe(pw)
	} else {
		if err := r.activity("Resuming previous run..."); err != nil {
			return err
		}
	}
	var chunkedOption *bool
	if r.env.given("chunked") {
		chunkedOption = &r.env.Chunked
	}
	v, err := s.Run(r.ctx, backup.RunOptions{
		Chunked:     chunkedOption,
		SpoolMax:    spool,
		To:          to,
		Incremental: r.env.Incremental,
		Full:        r.env.Full,
		KeepArchive: r.env.KeepArchive,
		Output:      r.env.Output,
		Compression: r.env.Compression,
		Level:       r.env.CompressionLevel,
		Class:       r.env.StorageClass,
		Mode:        r.env.ArchiveMode,
		Prefix:      r.env.Prefix,
		Password:    pw,
		Confirm: func(ctx context.Context, message string) error {
			return confirm(ctx, message, r.env.AssumeYes)
		},
	})
	if err != nil {
		return err
	}
	return reportRun(r, s, v)
}

func parseSpool(r *runtime, s *backup.Service, chunked bool) (int64, error) {
	var spool int64
	var err error
	if r.env.SpoolMax != "" {
		if !chunked && !s.Pending() {
			return 0, fmt.Errorf("cli: --spool-max requires --chunked")
		}
		spool, err = backup.ParseSpoolSize(r.env.SpoolMax)
		if err != nil {
			return 0, err
		}
		if spool < backup.MinimumSpoolMax {
			return 0, fmt.Errorf("cli: spool requires at least 2MiB")
		}
	}
	return spool, nil
}

func prepareRemotes(r *runtime, s *backup.Service) ([]string, error) {
	to, err := r.remoteIDs(r.env.To)
	if err != nil {
		return nil, err
	}
	if len(to) == 0 && !s.Pending() {
		to = s.Set.To
	}
	if len(to) == 0 && !s.Pending() {
		return nil, fmt.Errorf("cli: --to is required at creation or run time")
	}
	if !s.Pending() {
		if err = s.ValidateRoots(); err != nil {
			return nil, err
		}
	}
	required := to
	if s.Pending() {
		required, err = s.RequiredRemotes(r.ctx)
		if err != nil {
			return nil, err
		}
	}
	if err = r.stores(required); err != nil {
		return nil, err
	}
	if s.Set.CatalogTo == "" && len(to) > 0 {
		s.Set.CatalogTo = to[0]
	}
	return to, nil
}

func reportRun(r *runtime, s *backup.Service, v model.Snapshot) error {
	if v.ID == "" {
		if err := r.publishState(); err != nil {
			return err
		}
		return r.emit("no_changes", operationResult{
			Command: "run",
			State:   model.STATUS_COMPLETED,
			Set:     s.Set.ID,
		}, fmt.Sprintf("No changes in %q; no snapshot created.", s.Set.Name))
	}
	if err := r.publishState(); err != nil {
		return err
	}
	message := fmt.Sprintf("Created snapshot %s of %q.", v.ID, s.Set.Name)
	if _, err := os.Lstat(v.File); err == nil {
		message += fmt.Sprintf(" Archive kept at %q.", v.File)
	}
	return r.emit("snapshot", v, message)
}

func retry(r *runtime, args []string) error {
	unlock, err := requireSet(r, args)
	if err != nil {
		return err
	}
	defer unlock()
	s := r.service
	if !s.Pending() {
		repair, err := s.DirectoryRepairPending(r.ctx)
		if err != nil {
			return err
		}
		if repair {
			if err := r.replicateDirectory(); err != nil {
				return err
			}
			return r.result(fmt.Sprintf("Repaired registry copies of %q on %s.", s.Set.Name, r.remoteLabels(s.Set.To)))
		}
		return fmt.Errorf("cli: no pending operation")
	}
	work, err := r.pendingWork()
	if err != nil {
		return err
	}
	if r.env.KeepArchive {
		if err = s.RetainPendingArchive(r.ctx); err != nil {
			return err
		}
	}
	ids, err := s.RequiredRemotes(r.ctx)
	if err != nil {
		return err
	}
	if err = r.stores(ids); err != nil {
		return err
	}
	if err = r.syncStores(); err != nil {
		return err
	}
	if err = r.catalogSecret(true); err != nil {
		return err
	}
	defer wipe(s.CatalogPassword)
	if r.env.Archive != "" {
		if err = s.Relocate(r.ctx, r.env.Archive); err != nil {
			return err
		}
	}
	if err = s.Retry(r.ctx); err != nil {
		return err
	}
	if err := r.publishState(); err != nil {
		return err
	}
	return r.result(fmt.Sprintf("Completed %s for %q on %s.", work, s.Set.Name, r.remoteLabels(ids)))
}

func history(r *runtime, args []string) error {
	if err := count(args, 1); err != nil {
		return err
	}
	if err := r.openSet(args[0]); err != nil {
		return err
	}
	defer func() { wipe(r.service.CatalogPassword) }()
	if err := r.readableCatalog(); err != nil {
		return err
	}
	if r.env.Refresh {
		if err := r.stores(r.service.Set.To); err != nil {
			return err
		}
		progress, err := r.startActivity("Refreshing archive availability")
		if err != nil {
			return err
		}
		err = r.service.Refresh(r.ctx)
		progress.Stop()
		if err != nil {
			return err
		}
	}
	seen := 0
	err := r.service.History(r.ctx, func(v model.Snapshot, ls []model.Location) error {
		if seen == 0 && !r.env.jsonOutput() {
			if err := r.result(fmt.Sprintf("%-36s  %-20s  %-11s  %10s  %s", "SNAPSHOT", "CREATED", "TYPE", "SIZE", "COPIES")); err != nil {
				return err
			}
		}
		seen++
		date := "-"
		if !v.Imported {
			date = statusTime(&v.Created)
		} else if v.BackupDate != nil {
			date = statusTime(v.BackupDate)
		}
		mode := "full"
		if !v.Full {
			mode = "incremental"
		}
		return r.emit("snapshot", struct {
			Snapshot  model.Snapshot   `json:"snapshot"`
			Locations []model.Location `json:"locations"`
		}{v, ls}, fmt.Sprintf("%-36s  %-20s  %-11s  %10s  %s", v.ID, date, mode, compactSize(v.Size), r.locationSummary(ls)))
	})
	if err != nil {
		return err
	}
	if seen == 0 {
		return r.result(fmt.Sprintf("No snapshots found for %q.", r.service.Set.Name))
	}
	return nil

}

func browse(r *runtime, args []string) error {
	if err := count(args, 1); err != nil {
		return err
	}
	if err := r.openSet(args[0]); err != nil {
		return err
	}
	defer func() { wipe(r.service.CatalogPassword) }()
	if err := r.readableCatalog(); err != nil {
		return err
	}
	c, err := r.service.Catalog(r.ctx)
	if err != nil {
		return err
	}
	snapshot, err := backup.Resolve(r.ctx, c, r.env.Snapshot)
	c.Close()
	if err != nil {
		return err
	}
	seen := 0
	err = r.service.Browse(r.ctx, snapshot.ID, r.env.Path, r.env.Recursive, func(e model.Entry) error {
		if seen == 0 && !r.env.jsonOutput() {
			if err := r.result(fmt.Sprintf("%-10s  %10s  %s", "TYPE", "SIZE", "PATH")); err != nil {
				return err
			}
		}
		seen++
		size := compactSize(e.Size)
		if e.Type == "directory" {
			size = "-"
		}
		return r.emit("entry", struct {
			Snapshot string      `json:"snapshot"`
			Entry    model.Entry `json:"entry"`
		}{snapshot.ID, e}, fmt.Sprintf("%-10s  %10s  %s", e.Type, size, logger.Value(e.Path)))
	})
	if err != nil {
		return err
	}
	if seen == 0 {
		return r.emptyResult("entries")
	}
	return nil

}

func list(r *runtime, args []string) error {
	if err := count(args, 0); err != nil {
		return err
	}
	if !r.env.Remote {
		seen := 0
		err := r.registry.Each(r.ctx, func(set model.Set) error {
			if seen == 0 && !r.env.jsonOutput() {
				if err := r.result(fmt.Sprintf("%-30s  %s", "SET", "ID")); err != nil {
					return err
				}
			}
			seen++
			name := set.Name
			if name == set.ID && set.CatalogTo != "" && set.CatalogTo != "local" {
				name = "(locked catalog)"
			}
			return r.emit("set", set, fmt.Sprintf("%-30s  %s", logger.Value(name), set.ID))
		})
		if err != nil {
			return err
		}
		if seen == 0 {
			return r.emptyInventory()
		}
		return nil
	}
	logger.Warn("list --remote is deprecated; use glesha catalog sync, then glesha status")
	if len(r.env.From) == 0 {
		return fmt.Errorf("cli: remote discovery requires --from")
	}
	ids, err := r.remoteIDs(r.env.From)
	if err != nil {
		return err
	}
	r.service = &backup.Service{Config: r.config, Budget: r.budget, Registry: r.registry, Stores: map[string]cloud.Store{}, Directory: r.root}
	if err = r.stores(ids); err != nil {
		return err
	}
	if err = r.catalogSecret(false); err != nil {
		return err
	}
	defer wipe(r.service.CatalogPassword)
	for _, id := range ids {
		if err = r.service.Discover(r.ctx, id, func(d backup.Descriptor) error {
			return r.emit("remote_set", d, fmt.Sprintf("%q  %s", d.Set.Name, d.Set.ID))
		}); err != nil {
			return err
		}
	}
	return nil
}

func catalog(r *runtime, args []string) error {
	if len(args) > 0 && args[0] == "unlock" {
		return catalogUnlock(r, args[1:])
	}
	if len(args) > 0 && args[0] == "sync" {
		return catalogSync(r, args[1:])
	}
	if len(args) > 0 && args[0] == "resolve" {
		return catalogResolve(r, args[1:])
	}
	if r.env.All || r.env.Keep != "" || r.env.Authority != "" {
		return fmt.Errorf("cli: --all requires catalog sync; --keep and --authority require catalog resolve")
	}
	if err := count(args, 2); err != nil {
		return err
	}
	operation, name := args[0], args[1]
	if !knownHelpAction("catalog", operation) {
		return fmt.Errorf("cli: unknown catalog action %q; see glesha help catalog", operation)
	}

	if err := r.openSet(name); err != nil {
		return err
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if operation == "abandon" {
		work, err := r.pendingWork()
		if err != nil {
			return err
		}
		if err := r.service.Abandon(r.ctx); err != nil {
			return err
		}
		return r.result(fmt.Sprintf("Discarded pending %s for %q. Remote objects were kept.", work, r.service.Set.Name))
	}
	if err = r.readableCatalog(); err != nil {
		return err
	}
	if err = r.syncStores(); err != nil {
		return err
	}
	if err = r.catalogSecret(operation != "pull"); err != nil {
		return err
	}
	defer wipe(r.service.CatalogPassword)
	switch operation {
	case "pull":
		err = r.service.Pull(r.ctx)
	case "push":
		err = r.service.Push(r.ctx)
	case "reconcile":
		err = r.service.Reconcile(r.ctx)
	default:
		return fmt.Errorf("cli: unknown catalog operation")
	}
	r.service.RecordResult(r.ctx, "sync", err)
	if err != nil {
		return err
	}
	if operation == "pull" {
		if err := r.service.RefreshSet(r.ctx); err != nil {
			return err
		}
		return r.result(fmt.Sprintf("Pulled catalog of %q.", r.service.Set.Name))
	}
	if err := r.publishState(); err != nil {
		return err
	}
	verb := "Pushed"
	if operation == "reconcile" {
		verb = "Reconciled"
	}
	return r.result(fmt.Sprintf("%s catalog of %q.", verb, r.service.Set.Name))

}

func (r *runtime) locationSummary(locations []model.Location) string {
	var copies []string
	for _, location := range locations {
		state := "readable"
		if location.Cold {
			state = "retrieval required"
			if strings.Contains(location.Restore, `ongoing-request="true"`) {
				state = "retrieval pending"
			}
		}
		class := location.ObservedClass
		if class == "" {
			class = location.CurrentClass
		}
		detail := logger.Value(r.remoteLabel(location.Provider)) + ": " + state
		if class != "" {
			detail += " (" + class + ")"
		}
		copies = append(copies, detail)
	}
	if len(copies) == 0 {
		return "-"
	}
	return strings.Join(copies, ", ")
}

// pendingWork names the pending operation, such as "upload of snapshot ID".
func (r *runtime) pendingWork() (string, error) {
	if !r.service.Pending() {
		return "", fmt.Errorf("cli: no pending operation")
	}
	kind, snapshot, err := r.service.PendingOperation(r.ctx)
	if err != nil {
		return "", err
	}
	switch kind {
	case "run":
		return "upload of snapshot " + snapshot, nil
	case "push":
		return "catalog push", nil
	case "storage-class":
		return "storage class change", nil
	case "move":
		return "move", nil
	}
	return kind, nil
}

func changedFields(before, after model.Set) ([]string, error) {
	var a, b map[string]json.RawMessage
	for _, v := range []struct {
		set model.Set
		out *map[string]json.RawMessage
	}{{before, &a}, {after, &b}} {
		data, err := json.Marshal(v.set)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, v.out); err != nil {
			return nil, err
		}
	}
	var fields []string
	for k, v := range b {
		if string(a[k]) != string(v) {
			fields = append(fields, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields, nil
}
