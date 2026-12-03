package spotify

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeSpotify serves the token endpoint, the embed pages and the given API
// routes. Unmatched paths answer 404 like the real API.
func fakeSpotify(t *testing.T, routes map[string]func(w http.ResponseWriter)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3600}`))
			return
		}
		for prefix, h := range routes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				h(w)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"status":404,"message":"Resource not found"}}`))
	}))
	t.Cleanup(srv.Close)

	oldBase, oldToken, oldEmbed := apiBase, tokenURL, embedBase
	apiBase, tokenURL, embedBase = srv.URL+"/v1", srv.URL+"/token", srv.URL+"/embed"
	t.Cleanup(func() { apiBase, tokenURL, embedBase = oldBase, oldToken, oldEmbed })
	return NewClient("id", "secret")
}

// embedPage serves a minimal Spotify embed page with the given trackList JSON.
func embedPage(trackList string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`<html><body><script id="__NEXT_DATA__" type="application/json">` +
			`{"props":{"pageProps":{"state":{"data":{"entity":{"type":"playlist","trackList":` + trackList + `}}}}}}` +
			`</script></body></html>`))
	}
}

func TestSpotifyOwnedPlaylistGivesClearError(t *testing.T) {
	c := fakeSpotify(t, nil) // API and embed page both 404
	_, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/37i9dQZEVXgPc7ftjfVTKA?si=a32d2fe782424eb1", 50)
	if !errors.Is(err, ErrSpotifyOwnedPlaylist) {
		t.Fatalf("got %v, want ErrSpotifyOwnedPlaylist", err)
	}
}

func TestEditorialPlaylistFallsBackToEmbed(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/embed/playlist/": embedPage(`[{"title":"Babydoll","subtitle":"Jamie Miller"},{"title":"Golden","subtitle":"HUNTR/X, EJAE, AUDREY NUNA"}]`),
	}) // the API itself 404s, as it does for every Spotify-made playlist
	tracks, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M", 50)
	if err != nil || len(tracks) != 2 {
		t.Fatalf("got %+v, %v", tracks, err)
	}
	if tracks[1].Name != "Golden" || tracks[1].Artist != "HUNTR/X" {
		t.Errorf("artist should be the first credited one, got %+v", tracks[1])
	}
}

func TestPersonalPlaylistWithEmptyEmbedGivesClearError(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/embed/playlist/": embedPage(`[]`), // Wrapped / Daily Mix: empty for logged-out visitors
	})
	_, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/37i9dQZEVXgPc7ftjfVTKA", 50)
	if !errors.Is(err, ErrSpotifyOwnedPlaylist) {
		t.Fatalf("got %v, want ErrSpotifyOwnedPlaylist", err)
	}
}

func TestEmbedTrackLimit(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/embed/playlist/": embedPage(`[{"title":"a","subtitle":"x"},{"title":"b","subtitle":"x"},{"title":"c","subtitle":"x"}]`),
	})
	tracks, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/37i9dQZF1Dtest", 2)
	if err != nil || len(tracks) != 2 {
		t.Fatalf("got %d tracks, %v; want 2", len(tracks), err)
	}
}

func TestEmbedLayoutChangeIsReported(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/embed/playlist/": func(w http.ResponseWriter) { _, _ = w.Write([]byte(`<html>new layout</html>`)) },
	})
	if _, err := c.getEmbedPlaylistTracks("x", 50); err == nil || !strings.Contains(err.Error(), "layout changed") {
		t.Fatalf("got %v, want a layout-changed error", err)
	}
}

func TestOtherPlaylistErrorsAreReported(t *testing.T) {
	c := fakeSpotify(t, nil)
	_, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/0abcUserPlaylist", 50)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || errors.Is(err, ErrSpotifyOwnedPlaylist) {
		t.Fatalf("got %v, want a plain 404 APIError", err)
	}
}

func TestPlaylistSkipsNullTracks(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/v1/playlists/": func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"items":[{"track":null},{"track":{"name":"Sign","artists":[{"name":"FLOW"}]}}]}`))
		},
	})
	tracks, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/0abc", 50)
	if err != nil || len(tracks) != 1 || tracks[0].Name != "Sign" || tracks[0].Artist != "FLOW" {
		t.Fatalf("got %+v, %v", tracks, err)
	}
}

func TestAlbumLinksWork(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/v1/albums/": func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"items":[{"name":"Colors","artists":[{"name":"FLOW"}]}]}`))
		},
	})
	tracks, err := c.GetPlaylistTracks("https://open.spotify.com/album/4abcAlbum?si=x", 50)
	if err != nil || len(tracks) != 1 || tracks[0].Name != "Colors" {
		t.Fatalf("got %+v, %v", tracks, err)
	}
}

func TestEmptyPlaylistIsAnError(t *testing.T) {
	c := fakeSpotify(t, map[string]func(http.ResponseWriter){
		"/v1/playlists/": func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"items":[]}`)) },
	})
	if _, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/0abc", 50); err == nil {
		t.Fatal("an empty playlist must not return a nil error")
	}
}
