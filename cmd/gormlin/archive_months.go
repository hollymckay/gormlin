package main

// Only chat transcripts are filed after publish. Legacy Jobs placement is
// handled exclusively by --prepare-job-recovery, before building indexes.
func (w *windowStartup) startArchiveMonthMover() {
	store := w.store
	w.afterPublishTask("archive_month_mover", func() {
		if store != nil {
			if _, err := store.MoveArchiveIntoMonths(w.ctx); err != nil {
				w.log.Info("conversation archive not filed by month this start", "module", "conversation", "cause", err.Error(),
					"effect", "archived chats stay where they are and are read there; the next start tries again")
			}
		}
	})
}
