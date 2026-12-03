package spotify

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeSpotify serves the token endpoint and the given API routes.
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

	oldBase, oldToken := apiBase, tokenURL
	apiBase, tokenURL = srv.URL+"/v1", srv.URL+"/token"
	t.Cleanup(func() { apiBase, tokenURL = oldBase, oldToken })
	return NewClient("id", "secret")
}

func TestSpotifyOwnedPlaylistGivesClearError(t *testing.T) {
	c := fakeSpotify(t, nil) // every API route 404s, like Spotify does for its own playlists
	_, err := c.GetPlaylistTracks("https://open.spotify.com/playlist/37i9dQZEVXgPc7ftjfVTKA?si=a32d2fe782424eb1", 50)
	if !errors.Is(err, ErrSpotifyOwnedPlaylist) {
		t.Fatalf("got %v, want ErrSpotifyOwnedPlaylist", err)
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
