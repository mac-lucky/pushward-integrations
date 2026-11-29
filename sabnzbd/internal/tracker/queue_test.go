package tracker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/sabnzbd/internal/sabnzbd"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

func TestQueueRows(t *testing.T) {
	since := time.Now()
	later := since.Add(time.Minute).Unix()
	history := []sabnzbd.HistorySlot{ // newest first, as SABnzbd sends it
		{Status: "Extracting", Name: "show.s01e03"},
		{Status: "Completed", Name: "show.s01e02", Bytes: 500 * oneMB, Completed: later},
		{Status: "Failed", Name: "show.s01e01", Completed: later},
		{Status: "Completed", Name: "yesterday", Bytes: oneMB, Completed: since.Add(-time.Hour).Unix()},
	}
	slots := []sabnzbd.QueueSlot{
		{Filename: "show.s01e04", Status: "Downloading", Percentage: "40", SizeLeft: "1.2 GB", TimeLeft: "0:02:00"},
		{Filename: "show.s01e05", Status: "Queued"},
		{Filename: "show.s01e06", Status: "Paused"},
		{Filename: "show.s01e07", Status: "Propagating"},
	}
	rows, queued := queueRows(history, slots, since)
	want := []pushward.QueueRow{
		{Label: "show.s01e01", Status: pushward.QueueRowFailed},
		{Label: "show.s01e02", Status: pushward.QueueRowDone, Value: "500 MB"},
		{Label: "show.s01e03", Status: pushward.QueueRowActive, Value: "Extracting"},
		{Label: "show.s01e04", Status: pushward.QueueRowActive, Progress: pushward.Float64Ptr(0.4), Value: "1.2 GB"},
		{Label: "show.s01e05", Status: pushward.QueueRowPending},
		{Label: "show.s01e06", Status: pushward.QueueRowPending, Value: "Paused"},
		{Label: "show.s01e07", Status: pushward.QueueRowPending, Value: "Propagating"},
	}
	if !rowsEqual(rows, want) || queued != 0 {
		t.Fatalf("rows, queued =\n%+v, %d\nwant\n%+v, 0", rows, queued, want)
	}

	// Three more queued: the done row goes first, then the last of the queue.
	for _, f := range []string{"show.s01e08", "show.s01e09", "show.s01e10"} {
		slots = append(slots, sabnzbd.QueueSlot{Filename: f, Status: "Queued"})
	}
	rows, queued = queueRows(history, slots, since)
	if len(rows) != pushward.MaxQueueRows || queued != 1 || rows[1].Label != "show.s01e03" || rows[7].Label != "show.s01e09" {
		t.Errorf("rows, queued = %+v, %d, want 8 rows without the done one or the last queued, and 1 queued", rows, queued)
	}
}

// Nine failures and nothing queued: the oldest failure goes and nothing is
// counted as queued. With a download running it stays, still not queued.
func TestQueueRowsOverflowWithoutQueue(t *testing.T) {
	since := time.Now()
	var history []sabnzbd.HistorySlot
	for i := 9; i >= 1; i-- { // newest first
		history = append(history, sabnzbd.HistorySlot{Status: "Failed", Name: "nzb-" + string(rune('0'+i)), Completed: since.Unix() + int64(i)})
	}
	rows, queued := queueRows(history, nil, since)
	if len(rows) != pushward.MaxQueueRows || queued != 0 || rows[0].Label != "nzb-2" || rows[7].Label != "nzb-9" {
		t.Errorf("rows, queued = %+v, %d, want nzb-2..nzb-9 and 0 queued", rows, queued)
	}
	rows, queued = queueRows(history, []sabnzbd.QueueSlot{{Filename: "next", Status: "Downloading"}}, since)
	if len(rows) != pushward.MaxQueueRows || queued != 0 || rows[0].Label != "nzb-3" || rows[7].Label != "next" {
		t.Errorf("rows, queued = %+v, %d, want nzb-3..nzb-9, the download, and 0 queued", rows, queued)
	}
}

func rowsEqual(a, b []pushward.QueueRow) bool {
	return slices.EqualFunc(a, b, func(x, y pushward.QueueRow) bool {
		if (x.Progress == nil) != (y.Progress == nil) || (x.Progress != nil && *x.Progress != *y.Progress) {
			return false
		}
		return x.Label == y.Label && x.Status == y.Status && x.Value == y.Value
	})
}

// template: queue seeds a queue card with its own auto-end off, moves speed
// and ETA to the subtitle, and never sends the fields the server owns or
// refuses on a queue.
func TestTrackingLifecycle_Queue(t *testing.T) {
	sabSrv, sabMk := mockSABnzbd(t)
	pwSrv, calls, mu := testutil.MockPushWardServer(t)

	var queueReads int
	sabMk.setQueueFn(func() sabnzbd.Queue {
		queueReads++
		if queueReads <= 6 {
			q := lifecycleDownloadQueue("ubuntu-24.04.nzb")
			q.Slots[0].Status, q.Slots[0].Percentage, q.Slots[0].SizeLeft = "Downloading", "50", "250 MB"
			q.Slots = append(q.Slots, sabnzbd.QueueSlot{Filename: "debian-13.nzb", Status: "Queued"})
			return q
		}
		return sabnzbd.Queue{Status: "Idle", MB: "0", MBLeft: "0"}
	})
	// Both hooks run under the mock's lock, so they can share the counter.
	sabMk.setHistoryFn(func() sabnzbd.History {
		if queueReads <= 6 {
			return sabnzbd.History{}
		}
		return sabnzbd.History{Slots: []sabnzbd.HistorySlot{
			futureCompletedSlot("ubuntu-24.04"),
			{Status: "Failed", Name: "debian-13", Completed: time.Now().Add(time.Hour).Unix()},
		}}
	})

	cfg := testConfig()
	cfg.SABnzbd.URL = sabSrv.URL
	cfg.SABnzbd.Template = pushward.TemplateQueue
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := New(cfg, sabnzbd.NewClient(sabSrv.URL, "test-key"), pushward.NewClient(pwSrv.URL, "hlk_test"))
	tr.WebhookHandler(ctx)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/webhook", nil))
	tr.Wait()

	got := testutil.GetCalls(calls, mu)
	var seed pushward.UpdateRequest
	testutil.UnmarshalBody(t, got[1].Body, &seed)
	c := seed.Content
	if c.Template != pushward.TemplateQueue || c.Order != pushward.QueueOrderStatus || c.RowProgress != pushward.QueueRowProgressBar || c.AutoEnd == nil || *c.AutoEnd {
		t.Fatalf("seed = %s order %q row_progress %q auto_end %v", c.Template, c.Order, c.RowProgress, c.AutoEnd)
	}

	sawSpeed := false
	for _, call := range got[1:] {
		var raw struct{ Content map[string]any }
		testutil.UnmarshalBody(t, call.Body, &raw)
		for _, key := range []string{"state", "remaining_time", "live_progress", "end_date"} {
			if _, sent := raw.Content[key]; sent {
				t.Errorf("%s %s carries %s: %s", call.Method, call.Path, key, call.Body)
			}
		}
		var p pushward.PatchRequest
		testutil.UnmarshalBody(t, call.Body, &p)
		if p.Content != nil && p.Content.Subtitle != nil && strings.HasPrefix(*p.Content.Subtitle, "50.0 MB/s"+text.SepDot) {
			sawSpeed = true
			want := []pushward.QueueRow{
				{Label: "ubuntu-24.04.nzb", Status: pushward.QueueRowActive, Progress: pushward.Float64Ptr(0.5), Value: "250 MB"},
				{Label: "debian-13.nzb", Status: pushward.QueueRowPending},
			}
			if !rowsEqual(p.Content.Rows, want) {
				t.Errorf("download rows = %+v", p.Content.Rows)
			}
		}
	}
	if !sawSpeed {
		t.Error("no download frame with the speed and ETA in its subtitle")
	}

	end := testutil.LastActivityUpdate(t, got)
	want := []pushward.QueueRow{
		{Label: "debian-13", Status: pushward.QueueRowFailed},
		{Label: "ubuntu-24.04", Status: pushward.QueueRowDone, Value: "500 MB"},
	}
	if !rowsEqual(end.Rows, want) || !strings.HasPrefix(end.Subtitle, "500 MB") {
		t.Errorf("end rows %+v subtitle %q, want %+v and the summary", end.Rows, end.Subtitle, want)
	}
}

// A queue card cannot end without a row, and a card left over from a run on
// another template has none to inherit.
func TestCleanup_QueueSendsARow(t *testing.T) {
	pwSrv, calls, mu := testutil.MockPushWardServer(t)
	cfg := testConfig()
	cfg.SABnzbd.Template = pushward.TemplateQueue
	New(cfg, nil, pushward.NewClient(pwSrv.URL, "hlk_test")).Cleanup(context.Background())

	var req pushward.UpdateRequest
	testutil.UnmarshalBody(t, testutil.GetCalls(calls, mu)[0].Body, &req)
	if req.Content.Template != pushward.TemplateQueue || len(req.Content.Rows) != 1 {
		t.Errorf("cleanup = %s with %d rows, want a queue with one", req.Content.Template, len(req.Content.Rows))
	}
}
