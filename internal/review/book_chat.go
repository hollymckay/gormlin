package review

import (
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A change an agent proposes from a conversation has no DAG run, so no job
// file to sit beside: it is kept in reviews/<id>.json. Its RunID is that id
// with this prefix; the book and the page use it as they use a run's.
const chatRunPrefix = "chat-"

const chatFolder = "reviews"

func chatRun(run seam.OpaqueID) bool { return strings.HasPrefix(string(run), chatRunPrefix) }

func (b *book) writeRun(run string, file runFile) error {
	if !validRunName(run) {
		return errors.New("review: invalid run id")
	}
	if chatRun(seam.OpaqueID(run)) {
		return b.files.WriteJSON(chatFolder+"/"+run+".json", file)
	}
	return b.jobs.WriteSidecar(run, jobfiles.ReviewExt, file)
}

func (b *book) readRun(run string, into any) error {
	if !validRunName(run) {
		return errors.New("review: invalid run id")
	}
	if chatRun(seam.OpaqueID(run)) {
		return b.files.ReadJSON(chatFolder+"/"+run+".json", into)
	}
	return b.jobs.ReadSidecar(run, jobfiles.ReviewExt, into)
}

func (b *book) listRuns() ([]string, error) {
	runs, err := b.jobs.ListSidecars(jobfiles.ReviewExt)
	if err != nil || b.files == nil {
		return runs, err
	}
	names, err := b.files.List(chatFolder, ".json")
	for _, name := range names {
		if run := strings.TrimSuffix(name, ".json"); chatRun(seam.OpaqueID(run)) {
			runs = append(runs, run)
		}
	}
	return runs, err
}
