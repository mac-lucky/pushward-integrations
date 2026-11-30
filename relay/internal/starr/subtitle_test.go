package starr

import "testing"

func TestFormatSubtitle_SingleEpisode(t *testing.T) {
	series := SonarrSeries{Title: "Breaking Bad"}
	episodes := []SonarrEpisode{{SeasonNumber: 2, EpisodeNumber: 5}}
	got := FormatSubtitle(series, episodes, "1080p")
	want := "Breaking Bad - S02E05 · 1080p"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFormatSubtitle_MultipleEpisodes(t *testing.T) {
	series := SonarrSeries{Title: "Breaking Bad"}

	t.Run("consecutive", func(t *testing.T) {
		episodes := []SonarrEpisode{
			{SeasonNumber: 2, EpisodeNumber: 5},
			{SeasonNumber: 2, EpisodeNumber: 6},
			{SeasonNumber: 2, EpisodeNumber: 7},
		}
		got := FormatSubtitle(series, episodes, "1080p")
		want := "Breaking Bad - S02E05-E07 · 1080p"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("non-consecutive", func(t *testing.T) {
		episodes := []SonarrEpisode{
			{SeasonNumber: 2, EpisodeNumber: 5},
			{SeasonNumber: 2, EpisodeNumber: 7},
		}
		got := FormatSubtitle(series, episodes, "1080p")
		want := "Breaking Bad - S02E05, S02E07 · 1080p"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("unsorted input", func(t *testing.T) {
		episodes := []SonarrEpisode{
			{SeasonNumber: 2, EpisodeNumber: 7},
			{SeasonNumber: 2, EpisodeNumber: 5},
			{SeasonNumber: 2, EpisodeNumber: 6},
		}
		got := FormatSubtitle(series, episodes, "720p")
		want := "Breaking Bad - S02E05-E07 · 720p"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestFormatSubtitle_FullSeason(t *testing.T) {
	series := SonarrSeries{Title: "Breaking Bad"}
	episodes := make([]SonarrEpisode, 13)
	for i := range episodes {
		episodes[i] = SonarrEpisode{SeasonNumber: 2, EpisodeNumber: i + 1}
	}
	got := FormatSubtitle(series, episodes, "1080p")
	want := "Breaking Bad - Season 2 (13 episodes) · 1080p"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFormatSubtitle_MissingParts(t *testing.T) {
	ep := []SonarrEpisode{{SeasonNumber: 1, EpisodeNumber: 5}}
	cases := []struct {
		name     string
		series   SonarrSeries
		episodes []SonarrEpisode
		quality  string
		want     string
	}{
		{"nothing", SonarrSeries{}, nil, "", "Sonarr"},
		{"quality only", SonarrSeries{}, nil, "1080p", "1080p"},
		{"episode only", SonarrSeries{}, ep, "", "S01E05"},
		{"episode and quality", SonarrSeries{}, ep, "1080p", "S01E05 · 1080p"},
		{"title only", SonarrSeries{Title: "Breaking Bad"}, nil, "", "Breaking Bad"},
		{"title and quality", SonarrSeries{Title: "Breaking Bad"}, nil, "1080p", "Breaking Bad · 1080p"},
	}
	for _, c := range cases {
		if got := FormatSubtitle(c.series, c.episodes, c.quality); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRadarrSubtitle_NoTitle(t *testing.T) {
	if got, want := radarrSubtitle("", "1080p"), "Radarr · 1080p"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := radarrSubtitle("", ""), "Radarr"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
