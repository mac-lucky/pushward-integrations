package starr

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// The apps group a source's notifications by thread id and head a media group
// with its series_title or media_title and poster, so these compare the whole
// push, absent fields included.

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../testdata", name)) // #nosec G304 -- fixture path under relay/testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// onlyNotification posts payload to route and returns the one call it made,
// which has to be a notification.
func onlyNotification(t *testing.T, route, payload string) pushward.SendNotificationRequest {
	t.Helper()
	mux, _, calls, mu := newHandler(t, testConfig())
	if w := sendRaw(t, mux, route, payload); w.Code != http.StatusOK {
		t.Fatalf("POST %s: %d %s", route, w.Code, w.Body.String())
	}
	recorded := testutil.GetCalls(calls, mu)
	if len(recorded) != 1 || recorded[0].Method != http.MethodPost || recorded[0].Path != "/notifications" {
		t.Fatalf("calls = %v, want one POST /notifications", pathsOf(recorded))
	}
	var got pushward.SendNotificationRequest
	testutil.UnmarshalBody(t, recorded[0].Body, &got)
	return got
}

func assertNotification(t *testing.T, got, want pushward.SendNotificationRequest) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(g) != string(w) {
		t.Errorf("notification\n got %s\nwant %s", g, w)
	}
}

func TestManualInteractionPush(t *testing.T) {
	const (
		sonarrRelease = "Breaking.Bad.S02E05.1080p.HDTV.x264-GROUP"
		radarrRelease = "Inception.2010.1080p.BluRay.x264-SPARKS"
		byIDReason    = "Found matching series via grab history, but release was matched to series by ID. Automatic import is not possible."
	)
	tests := []struct {
		name, route, payload string
		want                 pushward.SendNotificationRequest
	}{
		{
			name:    "sonarr series joins the series thread",
			route:   "/sonarr",
			payload: fixture(t, "sonarr/manual_interaction_series.json"),
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          "Breaking Bad - S02E05" + text.SepDot + "HDTV-1080p",
				Body:              "Import needs attention" + text.SepDot + "No files found are eligible for import in /downloads/" + sonarrRelease,
				ThreadID:          "media-tv-81189",
				CollapseID:        "sonarr-manual-interaction-e10c7270f893",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Media:             pushward.MediaImage("https://artworks.thetvdb.com/banners/posters/81189-10.jpg"),
				Metadata:          map[string]string{"series_title": "Breaking Bad", "tvdb_id": "81189"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:    "radarr movie joins the movie thread",
			route:   "/radarr",
			payload: fixture(t, "radarr/manual_interaction_movie.json"),
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          "Inception (2010)",
				Body:              "Import needs attention" + text.SepDot + "No files found are eligible for import in /downloads/" + radarrRelease,
				ThreadID:          "media-movie-27205",
				CollapseID:        "radarr-manual-interaction-e10c7270f893",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Media:             pushward.MediaImage("https://image.tmdb.org/t/p/original/inception-poster.jpg"),
				Metadata:          map[string]string{"media_title": "Inception (2010)", "tmdb_id": "27205"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:  "a reason that does not name the release keeps it on its own line",
			route: "/sonarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"series":{"id":1,"title":"Breaking Bad","tvdbId":81189},
				"episodes":[{"id":67,"episodeNumber":5,"seasonNumber":2},{"id":68,"episodeNumber":6,"seasonNumber":2}],
				"downloadInfo":{"quality":"HDTV-1080p","title":"` + sonarrRelease + `",
					"statusMessages":[{"title":"` + sonarrRelease + `","messages":["` + byIDReason + `"]}]}}`,
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          "Breaking Bad - S02E05-E06" + text.SepDot + "HDTV-1080p",
				Body:              "Import needs attention" + text.SepDot + byIDReason + "\n" + sonarrRelease,
				ThreadID:          "media-tv-81189",
				CollapseID:        "sonarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Metadata:          map[string]string{"series_title": "Breaking Bad", "tvdb_id": "81189"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:  "no reason leaves the release under the lead",
			route: "/radarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"movie":{"id":1,"title":"Inception","year":2010,"tmdbId":27205},
				"downloadInfo":{"quality":"Bluray-1080p","title":"` + radarrRelease + `","statusMessages":[]}}`,
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          "Inception (2010)",
				Body:              "Import needs attention\n" + radarrRelease,
				ThreadID:          "media-movie-27205",
				CollapseID:        "radarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Metadata:          map[string]string{"media_title": "Inception (2010)", "tmdb_id": "27205"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			// Without the id there is no series thread to join, and a series
			// title on the sonarr thread would head that whole group.
			name:  "a series without a tvdb id sends the unmatched push",
			route: "/sonarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"series":{"id":7,"title":"Breaking Bad","images":[{"coverType":"poster","remoteUrl":"https://artworks.thetvdb.com/banners/posters/81189-10.jpg"}]},
				"downloadInfo":{"quality":"HDTV-1080p","title":"` + sonarrRelease + `"},
				"downloadStatusMessages":[{"title":"` + sonarrRelease + `","messages":["` + byIDReason + `"]}]}`,
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          sonarrRelease,
				Body:              byIDReason,
				ThreadID:          "sonarr",
				CollapseID:        "sonarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:  "a movie without a tmdb id sends the unmatched push",
			route: "/radarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"movie":{"id":1,"title":"Inception","year":2010,"images":[{"coverType":"poster","remoteUrl":"https://image.tmdb.org/t/p/original/inception-poster.jpg"}]},
				"downloadInfo":{"quality":"Bluray-1080p","title":"` + radarrRelease + `"},
				"downloadStatusMessages":[{"title":"` + radarrRelease + `","messages":["Unknown Movie"]}]}`,
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          radarrRelease,
				Body:              "Unknown Movie",
				ThreadID:          "radarr",
				CollapseID:        "radarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:    "sonarr without a series shows the reason",
			route:   "/sonarr",
			payload: fixture(t, "sonarr/manual_interaction_unknown_series.json"),
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          "Some.Unmatched.Show.S01E01.1080p.WEB-DL.H264-GROUP",
				Body:              "Unknown Series",
				ThreadID:          "sonarr",
				CollapseID:        "sonarr-manual-interaction-767ac96b6547",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:    "radarr without a movie shows the reason",
			route:   "/radarr",
			payload: fixture(t, "radarr/manual_interaction_unknown_movie.json"),
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          "Some.Unmatched.Movie.2024.2160p.WEB-DL.DDP5.1.H265-GROUP",
				Body:              "Unknown Movie",
				ThreadID:          "radarr",
				CollapseID:        "radarr-manual-interaction-767ac96b6547",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			name:  "sonarr without a series or a reason keeps the default body",
			route: "/sonarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"downloadInfo":{"quality":"HDTV-1080p","title":"` + sonarrRelease + `"},
				"downloadStatusMessages":[{"title":"` + sonarrRelease + `","messages":[" "]}]}`,
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          sonarrRelease,
				Body:              manualInteractionDefaultReason,
				ThreadID:          "sonarr",
				CollapseID:        "sonarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			// A movie object without a title names nothing the push could show.
			name:  "a movie without a title is treated as no movie",
			route: "/radarr",
			payload: `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"movie":{"id":1,"tmdbId":27205},
				"downloadInfo":{"quality":"Bluray-1080p","title":"` + radarrRelease + `","statusMessages":[]}}`,
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          radarrRelease,
				Body:              manualInteractionDefaultReason,
				ThreadID:          "radarr",
				CollapseID:        "radarr-manual-interaction-f45e1b72e371",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Push:              pushward.BoolPtr(true),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertNotification(t, onlyNotification(t, tc.route, tc.payload), tc.want)
		})
	}
}

// However long the reason Radarr or Sonarr sends, or the release name, the
// push stays inside the 4096 characters the API takes for a body: the reason
// is cut to 500 characters and the release name to 200, on the media thread
// and on the unmatched push.
func TestManualInteractionBodyBounded(t *testing.T) {
	reason := strings.Repeat("No files found are eligible for import. ", 150)
	release := strings.Repeat("Some.Very.Long.Release.Name.", 120)
	info := `"downloadInfo":{"quality":"HDTV-1080p","title":"` + release + `"},
		"downloadStatusMessages":[{"title":"x","messages":["` + reason + `"]}]`
	cut := text.Truncate(strings.TrimSpace(reason), 500)
	for _, tc := range []struct {
		name, payload, body string
	}{
		{
			"media thread",
			`{"eventType":"ManualInteractionRequired","downloadId":"dl-1",
				"series":{"id":1,"title":"Breaking Bad","tvdbId":81189},
				"episodes":[{"id":67,"episodeNumber":5,"seasonNumber":2}],` + info + `}`,
			"Import needs attention" + text.SepDot + cut + "\n" + text.Truncate(release, 200),
		},
		{"unmatched", `{"eventType":"ManualInteractionRequired","downloadId":"dl-1",` + info + `}`, cut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := onlyNotification(t, "/sonarr", tc.payload)
			if n := utf8.RuneCountInString(got.Body); n > 4096 {
				t.Fatalf("body of %d characters", n)
			}
			if got.Body != tc.body {
				t.Errorf("body\n got %q\nwant %q", got.Body, tc.body)
			}
		})
	}
}

// The import of a download still takes back its manual-interaction push under
// ?retract=1 when that push went on the series thread.
func TestManualInteractionOnMediaThreadRetractedOnImport(t *testing.T) {
	h, calls, mu := notifyHandler(t, testutil.MockOptions{})
	postStarr(t, h, "/sonarr?retract=1", fixture(t, "sonarr/manual_interaction_series.json"))
	postStarr(t, h, "/sonarr?retract=1", fixture(t, "sonarr/download.json"))

	recorded := testutil.GetCalls(calls, mu)
	ns := notificationsIn(t, recorded)
	if len(ns) == 0 || ns[0].ThreadID != "media-tv-81189" {
		t.Fatalf("notifications = %+v, want the manual-interaction push on media-tv-81189 first", ns)
	}
	if rs := retractsIn(t, recorded); len(rs) != 1 || rs[0] != ns[0].CollapseID {
		t.Errorf("retracts %q, want one for %s", rs, ns[0].CollapseID)
	}
}

// Application updates and health pushes are about the app, not a series or a
// movie, and keep their own threads.
func TestStarrAppPushesKeepTheirThreads(t *testing.T) {
	tests := []struct {
		route, fixture string
		want           pushward.SendNotificationRequest
	}{
		{
			route:   "/sonarr",
			fixture: "sonarr/application_update.json",
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr",
				Subtitle:          "4.0.14.2939" + text.SepArrow + "4.0.15.2941",
				Body:              "Updated" + text.SepDot + "4.0.14.2939" + text.SepArrow + "4.0.15.2941",
				ThreadID:          "sonarr",
				CollapseID:        "sonarr-update",
				Level:             pushward.LevelPassive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Metadata:          map[string]string{"previous_version": "4.0.14.2939", "new_version": "4.0.15.2941"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/radarr",
			fixture: "radarr/application_update.json",
			want: pushward.SendNotificationRequest{
				Title:             "Radarr",
				Subtitle:          "5.26.2.10099" + text.SepArrow + "5.27.5.10198",
				Body:              "Updated" + text.SepDot + "5.26.2.10099" + text.SepArrow + "5.27.5.10198",
				ThreadID:          "radarr",
				CollapseID:        "radarr-update",
				Level:             pushward.LevelPassive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Metadata:          map[string]string{"previous_version": "5.26.2.10099", "new_version": "5.27.5.10198"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/prowlarr",
			fixture: "prowlarr/application_update.json",
			want: pushward.SendNotificationRequest{
				Title:             "Prowlarr",
				Subtitle:          "1.24.3.4754" + text.SepArrow + "1.25.4.4818",
				Body:              "Updated" + text.SepDot + "1.24.3.4754" + text.SepArrow + "1.25.4.4818",
				ThreadID:          "prowlarr",
				CollapseID:        "prowlarr-update",
				Level:             pushward.LevelPassive,
				Source:            "prowlarr",
				SourceDisplayName: "Prowlarr",
				Metadata:          map[string]string{"previous_version": "1.24.3.4754", "new_version": "1.25.4.4818"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/sonarr",
			fixture: "sonarr/health.json",
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr Health",
				Subtitle:          "No indexers available with RSS sync enabled, Sonarr will not grab new release...",
				Body:              "Critical" + text.SepDot + "No indexers available with RSS sync enabled, Sonarr will not grab new releases automatically",
				ThreadID:          "sonarr-health",
				CollapseID:        "sonarr-health-indexerrsscheck",
				Level:             pushward.LevelActive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				URL:               "https://wiki.servarr.com/sonarr/system#no-indexers-available-with-rss-sync-enabled",
				Metadata:          map[string]string{"level": "error", "type": "IndexerRssCheck"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/sonarr",
			fixture: "sonarr/health_restored.json",
			want: pushward.SendNotificationRequest{
				Title:             "Sonarr Health",
				Subtitle:          "All indexers are available again",
				Body:              "Resolved" + text.SepDot + "All indexers are available again",
				ThreadID:          "sonarr-health",
				CollapseID:        "sonarr-health-indexerrsscheck",
				Level:             pushward.LevelPassive,
				Source:            "sonarr",
				SourceDisplayName: "Sonarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/radarr",
			fixture: "radarr/health.json",
			want: pushward.SendNotificationRequest{
				Title:             "Radarr Health",
				Subtitle:          "Indexer NZBgeek is unavailable due to failures",
				Body:              "Warning" + text.SepDot + "Indexer NZBgeek is unavailable due to failures",
				ThreadID:          "radarr-health",
				CollapseID:        "radarr-health-indexerstatuscheck",
				Level:             pushward.LevelActive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				URL:               "https://wiki.servarr.com/radarr/system#indexers-are-unavailable-due-to-failures",
				Metadata:          map[string]string{"level": "warning", "type": "IndexerStatusCheck"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/radarr",
			fixture: "radarr/health_restored.json",
			want: pushward.SendNotificationRequest{
				Title:             "Radarr Health",
				Subtitle:          "Indexer NZBgeek is available again",
				Body:              "Resolved" + text.SepDot + "Indexer NZBgeek is available again",
				ThreadID:          "radarr-health",
				CollapseID:        "radarr-health-indexerstatuscheck",
				Level:             pushward.LevelPassive,
				Source:            "radarr",
				SourceDisplayName: "Radarr",
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			route:   "/prowlarr",
			fixture: "prowlarr/health.json",
			want: pushward.SendNotificationRequest{
				Title:             "Prowlarr Health",
				Subtitle:          "Indexers unavailable due to failures: NZBgeek",
				Body:              "Warning" + text.SepDot + "Indexers unavailable due to failures: NZBgeek",
				ThreadID:          "prowlarr-health",
				CollapseID:        "prowlarr-health-indexerstatuscheck",
				Level:             pushward.LevelActive,
				Source:            "prowlarr",
				SourceDisplayName: "Prowlarr",
				URL:               "https://wiki.servarr.com/prowlarr/system#indexers-are-unavailable-due-to-failures",
				Metadata:          map[string]string{"level": "warning", "type": "IndexerStatusCheck"},
				Push:              pushward.BoolPtr(true),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			assertNotification(t, onlyNotification(t, tc.route, fixture(t, tc.fixture)), tc.want)
		})
	}
}

func TestManualInteractionReason(t *testing.T) {
	msgs := func(m ...string) []ManualDLStatusMsg { return []ManualDLStatusMsg{{Title: "t", Messages: m}} }
	for _, tc := range []struct {
		name string
		p    ManualInteractionPayload
		want string
	}{
		{"top level, as Radarr and Sonarr send it", ManualInteractionPayload{DownloadStatusMessages: msgs("Unknown Series")}, "Unknown Series"},
		{"inside downloadInfo", ManualInteractionPayload{DownloadInfo: ManualDLInfo{StatusMessages: msgs("Cannot import")}}, "Cannot import"},
		{"top level first", ManualInteractionPayload{
			DownloadStatusMessages: msgs("Unknown Series"),
			DownloadInfo:           ManualDLInfo{StatusMessages: msgs("Cannot import")},
		}, "Unknown Series"},
		{"first message with text", ManualInteractionPayload{DownloadStatusMessages: []ManualDLStatusMsg{
			{Title: "a.mkv"}, {Title: "b.mkv", Messages: []string{" ", " Not a sample "}},
		}}, "Not a sample"},
		{"none", ManualInteractionPayload{DownloadStatusMessages: msgs()}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := manualInteractionReason(&tc.p); got != tc.want {
				t.Errorf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// A tracked card flips to Needs attention with the reason Radarr and Sonarr
// send, cut to 100 characters; without one it keeps its series or movie line.
func TestManualInteractionCard(t *testing.T) {
	const (
		sonarrLine = "Breaking Bad - S02E05" + text.SepDot + "HDTV-1080p"
		radarrLine = "Radarr" + text.SepDot + "Inception (2010)" + text.SepDot + "Bluray-1080p"
		longReason = "Found matching series via grab history, but release was matched to series by ID. Automatic import is not possible."
	)
	noReasonSonarr := `{"eventType":"ManualInteractionRequired","downloadId":"SABnzbd_nzo_abc123",
		"series":{"id":1,"title":"Breaking Bad","tvdbId":81189},
		"episodes":[{"id":67,"episodeNumber":5,"seasonNumber":2}],
		"downloadInfo":{"quality":"HDTV-1080p","title":"Breaking.Bad.S02E05.1080p.HDTV.x264-GROUP"},
		"downloadStatusMessages":[]}`
	noReasonRadarr := `{"eventType":"ManualInteractionRequired","downloadId":"SABnzbd_nzo_abc123",
		"movie":{"id":1,"title":"Inception","year":2010,"tmdbId":27205},
		"downloadInfo":{"quality":"Bluray-1080p","title":"Inception.2010.1080p.BluRay.x264-SPARKS"}}`
	longSonarr := `{"eventType":"ManualInteractionRequired","downloadId":"SABnzbd_nzo_abc123",
		"series":{"id":1,"title":"Breaking Bad","tvdbId":81189},
		"episodes":[{"id":67,"episodeNumber":5,"seasonNumber":2}],
		"downloadInfo":{"quality":"HDTV-1080p","title":"Breaking.Bad.S02E05.1080p.HDTV.x264-GROUP"},
		"downloadStatusMessages":[{"title":"x","messages":["` + longReason + `"]}]}`
	for _, tc := range []struct {
		name, route, grab, manual, want string
	}{
		{
			"sonarr with a reason", "/sonarr", "sonarr/grab.json", fixture(t, "sonarr/manual_interaction_series.json"),
			"No files found are eligible for import in /downloads/Breaking.Bad.S02E05.1080p.HDTV.x264-GROUP",
		},
		{
			"radarr with a reason", "/radarr", "radarr/grab.json", fixture(t, "radarr/manual_interaction_movie.json"),
			"No files found are eligible for import in /downloads/Inception.2010.1080p.BluRay.x264-SPARKS",
		},
		{"sonarr without a reason", "/sonarr", "sonarr/grab.json", noReasonSonarr, sonarrLine},
		{"radarr without a reason", "/radarr", "radarr/grab.json", noReasonRadarr, radarrLine},
		{
			"a long reason is cut", "/sonarr", "sonarr/grab.json", longSonarr,
			"Found matching series via grab history, but release was matched to series by ID. Automatic import...",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, calls, mu := newHandler(t, testConfig())
			for _, payload := range []string{fixture(t, tc.grab), tc.manual} {
				if w := sendRaw(t, mux, tc.route, payload); w.Code != http.StatusOK {
					t.Fatalf("POST %s: %d %s", tc.route, w.Code, w.Body.String())
				}
			}
			var last *testutil.APICall
			for _, c := range testutil.GetCalls(calls, mu) {
				if c.Method == http.MethodPatch {
					last = &c
				}
			}
			if last == nil {
				t.Fatal("no activity update")
			}
			var got pushward.UpdateRequest
			testutil.UnmarshalBody(t, last.Body, &got)
			if want := manualInteractionUpdate(tc.want); !reflect.DeepEqual(got, want) {
				t.Errorf("card\n got %+v\nwant %+v", got, want)
			}
		})
	}
}
