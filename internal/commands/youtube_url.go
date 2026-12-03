package commands

import (
	"net/url"
	"strings"

	"aetrna-music/internal/music"
)

// MaxPlaylistTracks caps how many tracks one playlist link adds to the queue.
const MaxPlaylistTracks = 100

func isYouTubeHost(host string) bool {
	host = strings.TrimPrefix(strings.ToLower(host), "www.")
	host = strings.TrimPrefix(host, "m.")
	return host == "youtube.com" || host == "music.youtube.com" || host == "youtu.be"
}

// IsYouTubePlaylistURL reports a link to a whole playlist: it has a list=
// parameter and no particular video in it.
func IsYouTubePlaylistURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !isYouTubeHost(u.Host) {
		return false
	}
	return u.Query().Get("list") != "" && music.YouTubeVideoID(rawURL) == ""
}

// StripYouTubePlaylist drops the playlist part of a link to one video inside a
// playlist ("watch?v=X&list=Y", as YouTube shares it), so only that video
// plays instead of yt-dlp expanding the whole playlist.
func StripYouTubePlaylist(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !isYouTubeHost(u.Host) || music.YouTubeVideoID(rawURL) == "" {
		return rawURL
	}
	q := u.Query()
	if q.Get("list") == "" {
		return rawURL
	}
	for _, k := range []string{"list", "index", "start_radio", "pp"} {
		q.Del(k)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
