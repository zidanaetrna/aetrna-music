package commands

import "testing"

func TestIsYouTubePlaylistURL(t *testing.T) {
	cases := map[string]bool{
		"https://www.youtube.com/playlist?list=PLabc":                      true,
		"https://music.youtube.com/playlist?list=OLAK5uy_x":                true,
		"https://www.youtube.com/watch?v=c9yFK-ytqPg&list=PLabc&index=3":   false, // one video inside a playlist
		"https://youtu.be/c9yFK-ytqPg?list=PLabc":                          false,
		"https://www.youtube.com/watch?v=c9yFK-ytqPg":                      false,
		"https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M":         false,
		"daoko tactic":                                                     false,
	}
	for in, want := range cases {
		if got := IsYouTubePlaylistURL(in); got != want {
			t.Errorf("IsYouTubePlaylistURL(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestStripYouTubePlaylist(t *testing.T) {
	cases := map[string]string{
		"https://www.youtube.com/watch?v=c9yFK-ytqPg&list=PLabc&index=3": "https://www.youtube.com/watch?v=c9yFK-ytqPg",
		"https://www.youtube.com/watch?v=c9yFK-ytqPg&list=RDabc&start_radio=1&t=30": "https://www.youtube.com/watch?t=30&v=c9yFK-ytqPg",
		"https://youtu.be/c9yFK-ytqPg?list=PLabc&si=xyz":                 "https://youtu.be/c9yFK-ytqPg?si=xyz",
		"https://www.youtube.com/playlist?list=PLabc":                    "https://www.youtube.com/playlist?list=PLabc", // whole playlist: untouched
		"https://www.youtube.com/watch?v=c9yFK-ytqPg":                    "https://www.youtube.com/watch?v=c9yFK-ytqPg",
		"daoko tactic":                                                   "daoko tactic",
	}
	for in, want := range cases {
		if got := StripYouTubePlaylist(in); got != want {
			t.Errorf("StripYouTubePlaylist(%q) = %q, want %q", in, got, want)
		}
	}
}
