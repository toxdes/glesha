package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"glesha/internal/archive"
	"glesha/internal/cloud"
	"glesha/internal/database/model"
	"glesha/internal/database/repository"
)

func (s *Service) RequiredRemotes(ctx context.Context) ([]string, error) {
	p, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return nil, err
	}
	defer p.Close()
	kind, err := p.GetMeta(ctx, "operation")
	if err != nil {
		return nil, err
	}
	out := []string{}
	if kind == "run" {
		id, err := p.GetMeta(ctx, "pending_snapshot")
		if err != nil {
			return nil, err
		}
		v, err := p.Snapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		locations, err := p.Locations(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, remote := range strings.Split(v.Destinations, ",") {
			done := false
			for _, l := range locations {
				done = done || l.Provider == remote && l.Status == model.STATUS_COMPLETED
			}
			if !done {
				out = append(out, remote)
			}
		}
	} else if kind == "move" {
		value, _ := p.GetMeta(ctx, "move_to")
		out = append(out, s.Set.To...)
		out = append(out, value)
	} else if kind == "storage-class" {
		out, err = s.ClassRemotes(ctx, "")
		if err != nil {
			return nil, err
		}
	}
	if s.Set.CatalogTo != "" && s.Set.CatalogTo != "local" {
		out = append(out, s.Set.CatalogTo)
	}
	return out, nil
}
func (s *Service) Relocate(ctx context.Context, file string) error {
	p, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return err
	}
	defer p.Close()
	id, err := p.GetMeta(ctx, "pending_snapshot")
	if err != nil {
		return err
	}
	v, err := p.Snapshot(ctx, id)
	if err != nil {
		return err
	}
	if v.Layout == "chunked" {
		return fmt.Errorf("backup: chunked runs cannot relocate a complete archive")
	}
	file, err = filepath.Abs(file)
	if err != nil {
		return err
	}
	hash, size, err := archive.Hash(ctx, file)
	if err != nil || hash != v.Hash || size != v.Size {
		return fmt.Errorf("backup: relocated archive checksum mismatch")
	}
	v.File = file
	v.ReadyFile = ""
	if err = retainRunArchive(ctx, p); err != nil {
		return err
	}
	return p.PutSnapshot(ctx, v)
}

func (s *Service) RetainPendingArchive(ctx context.Context) error {
	p, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return err
	}
	defer p.Close()
	return retainRunArchive(ctx, p)
}

func retainRunArchive(ctx context.Context, c repository.Cataloger) error {
	kind, err := c.GetMeta(ctx, "operation")
	if err != nil {
		return err
	}
	if kind != "run" {
		return fmt.Errorf("backup: --keep-archive requires a pending run")
	}
	b, err := c.GetMeta(ctx, "request")
	if err != nil {
		return err
	}
	var request runRequest
	if err = json.Unmarshal([]byte(b), &request); err != nil {
		return err
	}
	if request.Chunked {
		return fmt.Errorf("backup: --keep-archive is unavailable for chunked runs")
	}
	request.AutoCleanup = false
	binary, err := json.Marshal(request)
	if err != nil {
		return err
	}
	return c.SetMeta(ctx, "request", string(binary))
}
func (s *Service) Retry(ctx context.Context) error {
	p, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return err
	}
	kind, err := p.GetMeta(ctx, "operation")
	p.Close()
	if err != nil {
		return err
	}
	switch kind {
	case "run":
		_, err = s.resumeRun(ctx, RunOptions{})
		return err
	case "push":
		return s.Push(ctx)
	case "storage-class":
		return s.StorageClass(ctx, "", "")
	case "move":
		return s.Move(ctx, "", RetrievalOptions{})
	}
	return fmt.Errorf("backup: unknown pending operation")
}
func (s *Service) Reconcile(ctx context.Context) error { return s.reconcile(ctx, "") }
func (s *Service) reconcile(ctx context.Context, keep string) error {
	if !s.Pending() {
		return fmt.Errorf("backup: no pending work")
	}
	p, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return err
	}
	defer p.Close()
	kind, err := p.GetMeta(ctx, "operation")
	if err != nil {
		return err
	}
	if kind != "run" && kind != "push" {
		return fmt.Errorf("backup: this operation requires explicit retry, not branch reconciliation")
	}
	// preserve the entire branch before replaying its snapshots into a fresh remote view
	saved := filepath.Join(s.Directory, "reconciliation-"+newID()+".db")
	if err = repository.Preserve(ctx, p, saved); err != nil {
		return err
	}
	stagedName := filepath.Join(s.Directory, "reconciled-"+newID()+".db")
	defer os.Remove(stagedName)
	peer, remove, err := s.scratch("reconcile")
	if err != nil {
		return err
	}
	defer remove()
	if err = peer.Pull(ctx); err != nil {
		return err
	}
	remote, err := peer.Catalog(ctx)
	if err != nil {
		return err
	}
	defer remote.Close()
	head, _ := remote.GetMeta(ctx, "head")
	err = p.EachSnapshot(ctx, func(v model.Snapshot) error {
		return reconcileSnapshot(ctx, p, remote, v, keep)
	})
	if err != nil {
		return err
	}
	head, err = s.resolveKeptHead(ctx, p, peer, keep, head)
	if err != nil {
		return err
	}
	if head != "" {
		if err = remote.SetMeta(ctx, "head", head); err != nil {
			return err
		}
	}
	if err = remote.SetMeta(ctx, "operation", "push"); err != nil {
		return err
	}
	if err = remote.Vacuum(ctx, stagedName); err != nil {
		return err
	}
	remote.Close()
	p.Close()
	if err = os.Rename(stagedName, s.pending()); err != nil {
		return err
	}
	return s.Push(ctx)
}

func reconcileSnapshot(ctx context.Context, p, remote repository.Cataloger, v model.Snapshot, keep string) error {
	if v.Status != model.STATUS_COMPLETED {
		return fmt.Errorf("backup: unfinished uploads cannot be reconciled")
	}
	existing, err := remote.Snapshot(ctx, v.ID)
	if err == nil {
		return reconcileExisting(ctx, p, remote, v, existing, keep)
	}
	if v.Parent != "" {
		if _, err = remote.Snapshot(ctx, v.Parent); err != nil {
			return fmt.Errorf("backup: missing remote ancestry")
		}
	}
	if err = p.EachEntry(ctx, v.ID, func(e model.Entry) error { return remote.PutEntry(ctx, v.ID, e) }); err != nil {
		return err
	}
	locations, err := p.Locations(ctx, v.ID)
	if err != nil {
		return err
	}
	for _, l := range locations {
		if err = remote.PutLocation(ctx, l); err != nil {
			return err
		}
	}
	return remote.Commit(ctx, v, archive.Stem(v.File), false)
}

func reconcileExisting(ctx context.Context, p, remote repository.Cataloger, v, existing model.Snapshot, keep string) error {
	if existing.Hash != v.Hash || !sameManifest(existing.Manifest, v.Manifest) {
		return fmt.Errorf("%w: snapshot identity differs", ErrConflict)
	}
	localLocations, err := p.Locations(ctx, v.ID)
	if err != nil {
		return err
	}
	remoteLocations, err := remote.Locations(ctx, v.ID)
	if err != nil {
		return err
	}
	different := len(localLocations) != len(remoteLocations)
	for i, l := range localLocations {
		if i >= len(remoteLocations) || !sameReference(l, remoteLocations[i]) {
			different = true
		}
	}
	if different {
		if keep == "" {
			return fmt.Errorf("%w: snapshot references differ; resolve using local or remote", ErrConflict)
		}
		if keep == "local" {
			for _, l := range localLocations {
				if err = remote.PutLocation(ctx, l); err != nil {
					return err
				}
			}
		}
	}
	if v.Layout == "chunked" {
		return reconcileChunks(ctx, remote, v, existing, keep)
	}
	return nil
}

func reconcileChunks(ctx context.Context, remote repository.Cataloger, v, existing model.Snapshot, keep string) error {
	if len(v.Chunks) != len(existing.Chunks) {
		return fmt.Errorf("%w: chunk identities differ", ErrConflict)
	}
	for i, ch := range v.Chunks {
		other := existing.Chunks[i]
		if ch.Hash != other.Hash || ch.Size != other.Size || len(ch.Locations) != len(other.Locations) {
			return fmt.Errorf("%w: chunk identities differ", ErrConflict)
		}
		for j, l := range ch.Locations {
			if !sameReference(l, other.Locations[j]) && keep == "" {
				return fmt.Errorf("%w: chunk references differ", ErrConflict)
			}
		}
	}
	if keep == "local" {
		if err := remote.PutSnapshot(ctx, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) resolveKeptHead(ctx context.Context, p repository.Cataloger, peer *Service, keep, head string) (string, error) {
	if keep == "local" {
		localHead, err := p.GetMeta(ctx, "head")
		if err != nil {
			return "", err
		}
		head = localHead
	}
	if keep == "remote" {
		if err := peer.loadDescriptor(ctx); err != nil {
			return "", err
		}
		s.Set = peer.Set
		if err := s.Registry.Save(ctx, s.Set); err != nil {
			return "", err
		}
	}
	return head, nil
}

func (s *Service) finishPending(ctx context.Context, c repository.Cataloger) error {
	compact := filepath.Join(s.Directory, "completed-"+newID()+".db")
	defer os.Remove(compact)
	if err := c.Vacuum(ctx, compact); err != nil {
		return err
	}
	completed, err := repository.NewCatalogRepository(ctx, compact)
	if err != nil {
		return err
	}
	err = clearOperation(ctx, completed)
	closeErr := completed.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := c.Close(); err != nil {
		return err
	}
	if err := os.Rename(compact, s.path()); err != nil {
		return err
	}
	return os.Remove(s.pending())
}

func (s *Service) ClassRemotes(ctx context.Context, id string) ([]string, error) {
	file := s.path()
	if s.Pending() {
		file = s.pending()
	}
	c, err := repository.NewCatalogRepository(ctx, file)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	saved, err := c.GetMeta(ctx, "class_snapshot")
	if err != nil {
		return nil, err
	}
	if saved != "" {
		id = saved
	}
	v, err := Resolve(ctx, c, id)
	if err != nil {
		return nil, err
	}
	locations, err := c.Locations(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range locations {
		remote, err := s.Registry.Remote(ctx, l.Provider)
		if err != nil {
			return nil, err
		}
		if cloud.CapabilitiesOf(remote.Kind).StorageClasses {
			out = append(out, l.Provider)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("backup: snapshot has no registered copy on a remote with storage classes")
	}
	return out, nil
}

func clearOperation(ctx context.Context, c repository.Cataloger) error {
	for _, key := range []string{"operation", "move_to", "move_set", "move_retrieval", "move_metadata_ready", "class_snapshot", "class_target"} {
		if err := c.SetMeta(ctx, key, ""); err != nil {
			return err
		}
	}
	return nil
}

// PendingOperation returns the kind of pending work and, for a run, its snapshot.
func (s *Service) PendingOperation(ctx context.Context) (kind, snapshot string, err error) {
	c, err := repository.NewCatalogRepository(ctx, s.pending())
	if err != nil {
		return "", "", err
	}
	defer c.Close()
	if kind, err = c.GetMeta(ctx, "operation"); err != nil || kind != "run" {
		return kind, "", err
	}
	snapshot, err = c.GetMeta(ctx, "pending_snapshot")
	return kind, snapshot, err
}
