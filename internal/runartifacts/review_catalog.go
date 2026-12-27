package runartifacts

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ResolveRunReviewSet(ctx context.Context, endpoint seam.SurfaceEndpoint, ref seam.RunReviewSetRef) (seam.RunReviewSetSource, error) {
	return s.resolveRunReviewSet(ctx, endpoint, ref)
}

// ValidateRunReviewSet resolves the same set for a writer; the transaction
// is not used.
func (s *Store) ValidateRunReviewSet(ctx context.Context, endpoint seam.SurfaceEndpoint, ref seam.RunReviewSetRef) (seam.RunReviewSetSource, error) {
	if s == nil || s.mem == nil {
		return seam.RunReviewSetSource{}, artifactError("review_set_transaction", "The run review set writer is unavailable.")
	}
	return s.resolveRunReviewSet(ctx, endpoint, ref)
}

func (s *Store) resolveRunReviewSet(ctx context.Context, endpoint seam.SurfaceEndpoint, ref seam.RunReviewSetRef) (seam.RunReviewSetSource, error) {
	out := seam.RunReviewSetSource{Reference: ref, Repositories: []seam.RunReviewRepositorySource{}}
	snap, err := s.reviewSetSnapshot(ctx, ref)
	if err != nil {
		return out, err
	}
	c := snap.Snapshot
	if c.SnapshotID != ref.SnapshotID || c.SourceSetID != ref.SourceSetID || c.SourceSetDigest != ref.Digest {
		out.Reference = seam.RunReviewSetRef{RunID: ref.RunID, SnapshotID: c.SnapshotID, SourceSetID: c.SourceSetID, CatalogRevision: c.Revision, Digest: c.SourceSetDigest}
	}
	run, err := s.sources.ReadRun(ctx, ref.RunID)
	if err != nil {
		return out, err
	}
	// Every digest is in the review book's file list, read once for the run;
	// no file contents are read.
	rows, err := s.sources.ReviewProposals(ctx, string(snap.Principal), ref.RunID)
	if err != nil {
		return out, err
	}
	proposals := make(map[seam.OpaqueID]catalogProposal, len(rows))
	for _, row := range rows {
		var proposal catalogProposal
		if json.Unmarshal([]byte(row.SnapshotJSON), &proposal) != nil {
			return out, artifactError("review_source_corrupt", "A retained worker proposal source is invalid.")
		}
		proposals[row.ID] = proposal
	}
	out.Parent = seam.ConversationCoordinate{ConversationID: seam.OpaqueID(run.ParentConversationID), StandingAgentID: seam.OpaqueID(run.ParentStandingAgentID), HeadID: seam.OpaqueID(run.ParentHeadID), Generation: int(run.ParentGeneration)}
	if out.Binding, out.RouteModel, err = dag.DecodeRunSelection(run.ParentBindingJSON); err != nil {
		return out, artifactError("review_set_binding", "The retained run parent binding is malformed.")
	}
	byLocation := map[string]int{}
	for _, file := range c.Files {
		if file.Group != seam.RunArtifactUncommitted || file.Repository == "" {
			continue
		}
		idx, ok := byLocation[file.LocationID]
		if !ok {
			out.Repositories = append(out.Repositories, seam.RunReviewRepositorySource{LocationID: file.LocationID, Repository: file.Repository, Files: []seam.RunReviewFileSource{}})
			idx = len(out.Repositories) - 1
			byLocation[file.LocationID] = idx
		}
		entry := seam.RunReviewFileSource{ArtifactID: file.ArtifactID, Path: file.Path, Sources: []seam.RunReviewSourceReference{}}
		for _, source := range file.Sources {
			digest, digestErr := s.reviewSourceDigest(ctx, proposals, ref.RunID, file.Repository, file.LocationID, file.Path, source)
			if digestErr != nil {
				if errors.Is(digestErr, errUnretained) {
					continue
				}
				return out, digestErr
			}
			entry.Sources = append(entry.Sources, seam.RunReviewSourceReference{RunArtifactSourceRef: source, Digest: digest})
		}
		if len(entry.Sources) > 0 {
			out.Repositories[idx].Files = append(out.Repositories[idx].Files, entry)
		}
	}
	if len(out.Repositories) == 0 {
		return out, artifactError("review_set_empty", "The exact snapshot has no complete uncommitted repository source set.")
	}
	return out, nil
}

// reviewSetSnapshot is the snapshot holding the run's uncommitted source set.
// When the one the operator saw is gone or no longer matches, the run's
// current set answers and the move is logged (gormlin:154 S4-21: capturing a
// set for review applies nothing; approval checks currency at apply time).
func (s *Store) reviewSetSnapshot(ctx context.Context, ref seam.RunReviewSetRef) (snapshotRecord, error) {
	snap, held := s.mem.snapshot(ref.SnapshotID, ref.RunID)
	if held && hasSourceSet(snap.Snapshot) && snap.Snapshot.SourceSetID == ref.SourceSetID && snap.Snapshot.SourceSetDigest == ref.Digest {
		return snap, nil
	}
	current, err := s.currentRecord(ctx, ref.RunID)
	if err != nil {
		return snapshotRecord{}, err
	}
	c := current.Snapshot
	if !hasSourceSet(c) {
		s.log.InfoContext(ctx, "run review set refused", "receipt", true, "run_id", ref.RunID, "requested_snapshot_id", ref.SnapshotID, "requested_snapshot_held", held,
			"snapshot_id", c.SnapshotID, "uncommitted_known", c.UncommittedCount != nil, "decision", "review_set_empty")
		return snapshotRecord{}, artifactError("review_set_empty", "This job has no uncommitted changes to review now.")
	}
	s.log.InfoContext(ctx, "run review set moved", "receipt", true, "run_id", ref.RunID, "requested_snapshot_id", ref.SnapshotID, "requested_snapshot_held", held,
		"snapshot_id", c.SnapshotID, "requested_source_set_id", ref.SourceSetID, "source_set_id", c.SourceSetID, "requested_digest", ref.Digest, "digest", c.SourceSetDigest, "decision", "snapshot_moved")
	return current, nil
}

func hasSourceSet(c catalogSnapshot) bool {
	return c.UncommittedCount != nil && *c.UncommittedCount > 0 && c.SourceSetID != "" && c.SourceSetDigest != ""
}

func (s *Store) reviewSourceDigest(ctx context.Context, proposals map[seam.OpaqueID]catalogProposal, run seam.OpaqueID, repository, location, path string, source seam.RunArtifactSourceRef) (string, error) {
	if source.SourceKind == "review_proposal" {
		proposal := proposals[source.SourceID]
		if proposal.RunSet != nil {
			for _, repo := range proposal.RunSet.Repositories {
				if repo.LocationID != location || repo.Snapshot.Repository != repository || canonicalLocationID(repository, "workspace", path) != location {
					continue
				}
				for _, file := range repo.Files {
					if file.Path != path {
						continue
					}
					for _, ref := range file.Sources {
						if sameArtifactSource(ref.RunArtifactSourceRef, source) {
							return ref.Digest, nil
						}
					}
				}
			}
			return "", artifactError("review_source_missing", "The exact aggregate proposal source and repository member are unavailable.")
		}
		if proposal.Snapshot.Repository != repository || canonicalLocationID(repository, "workspace", path) != location {
			return "", artifactError("review_source_missing", "The exact retained proposal repository is unavailable.")
		}
		for _, f := range proposal.Snapshot.Files {
			if f.Path == path && f.After != nil && len(f.After.SHA256) == 64 {
				return f.After.SHA256, nil
			}
		}
		return "", artifactError("review_source_missing", "The exact retained proposal file source is unavailable.")
	}
	version, ok, err := s.publishedVersion(ctx, run, source.SourceID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errUnretained
	}
	return version.Digest, nil
}

func sameArtifactSource(left, right seam.RunArtifactSourceRef) bool {
	return left.SourceID == right.SourceID && left.SourceKind == right.SourceKind && left.Publication == right.Publication && left.TaskID == right.TaskID && left.AttemptID == right.AttemptID && left.Revision == right.Revision
}
