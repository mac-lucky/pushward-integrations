package tracker

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mac-lucky/pushward-integrations/sabnzbd/internal/sabnzbd"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// queueHistoryLimit is how much history a queue frame reads. Finished jobs
// are the first rows dropped past pushward.MaxQueueRows, so a longer session
// than this loses nothing a card could show.
const queueHistoryLimit = 20

// queueFrame is what a queue-template frame sends in place of state and
// progress, which the server fills on a queue: the session's jobs as rows, and
// the state line ("45.0 MB/s", "Extracting...") moved into the subtitle with
// the ETA and the jobs that did not fit. rows is nil when SABnzbd did not
// answer, and a patch without rows keeps the ones stored.
func (t *Tracker) queueFrame(ctx context.Context, state string, remaining *int) (rows []pushward.QueueRow, subtitle string) {
	queued := 0
	queue, err := t.sab.GetQueue(ctx)
	if err == nil {
		var history *sabnzbd.History
		if history, err = t.sab.GetHistory(ctx, 0, queueHistoryLimit); err == nil {
			rows, queued = queueRows(history.Slots, queue.Slots, t.sessionStart)
		}
	}
	if err != nil {
		slog.Warn("failed to read the queue rows, keeping the last ones", "error", err)
	}
	parts := make([]string, 0, 3)
	if state != "" {
		parts = append(parts, state)
	}
	if rem := positiveRemaining(remaining); rem != nil {
		parts = append(parts, formatDuration(*rem))
	}
	if queued > 0 {
		parts = append(parts, fmt.Sprintf("+%d queued", queued))
	}
	return rows, strings.Join(parts, text.SepDot)
}

// queueRows turns the session's jobs into rows, oldest first: finished ones
// from the history (done with their size, or failed), the ones in
// post-processing (active, with the step), then the queue in its order (the
// downloading slot active with its percentage and size left; paused and
// propagating ones pending with that word). Past pushward.MaxQueueRows the
// oldest done rows go first, then the last waiting slot of the queue, which
// queued counts, then the oldest of the rest.
func queueRows(history []sabnzbd.HistorySlot, slots []sabnzbd.QueueSlot, since time.Time) (rows []pushward.QueueRow, queued int) {
	for _, s := range slices.Backward(history) {
		row := pushward.QueueRow{Label: cmp.Or(s.Name, "Download")}
		switch {
		case ppStatuses[s.Status]:
			row.Status, row.Value = pushward.QueueRowActive, s.Status
		case s.Completed < since.Unix():
			continue
		case s.Status == "Completed":
			row.Status, row.Value = pushward.QueueRowDone, formatSize(float64(s.Bytes)/(1024*1024))
		case s.Status == "Failed":
			row.Status = pushward.QueueRowFailed
		default:
			continue
		}
		rows = append(rows, row)
	}
	for _, s := range slots {
		row := pushward.QueueRow{Label: cmp.Or(s.Filename, "Download"), Status: pushward.QueueRowPending}
		switch s.Status {
		case "Downloading":
			row.Status, row.Value = pushward.QueueRowActive, cmp.Or(s.SizeLeft, s.TimeLeft)
			if p, err := strconv.ParseFloat(s.Percentage, 64); err == nil {
				row.Progress = pushward.Float64Ptr(min(max(p/100, 0), 1))
			}
		case sabnzbd.StatusPaused, sabnzbd.SlotPropagating:
			row.Value = s.Status
		}
		rows = append(rows, row)
	}
	for len(rows) > pushward.MaxQueueRows {
		i := slices.IndexFunc(rows, func(r pushward.QueueRow) bool { return r.Status == pushward.QueueRowDone })
		if i < 0 {
			// Only a queue slot is pending; with none left, rows[0] is the
			// oldest history row, a failure or a job in post-processing.
			i = 0
			for j, r := range slices.Backward(rows) {
				if r.Status == pushward.QueueRowPending {
					i = j
					queued++
					break
				}
			}
		}
		rows = slices.Delete(rows, i, i+1)
	}
	return pushward.ClampQueueRows(rows), queued
}
