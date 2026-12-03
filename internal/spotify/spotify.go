package spotify

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Client struct {
	clientID     string
	clientSecret string
	accessToken  string
	tokenExpiry  time.Time
	httpClient   *http.Client
	mu           sync.RWMutex
}

type SpotifyTrack struct {
	Name   string `json:"name"`
	Artist string `json:"artist"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

func NewClient(clientID, clientSecret string) *Client {
	if clientID == "" || clientSecret == "" {
		return nil
	}
	return &Client{
		clientID:     clientID,
		clientSecret: clientSecret,
		httpClient:   &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *Client) authenticate() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if time.Now().Before(c.tokenExpiry) && c.accessToken != "" {
		return nil
	}

	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", c.clientID, c.clientSecret)))
	data := url.Values{}
	data.Set("grant_type", "client_credentials")

	req, err := http.NewRequest("POST", tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("spotify auth failed with status: %s", resp.Status)
	}

	var tokenRes tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tokenRes); err != nil {
		return err
	}

	c.accessToken = tokenRes.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(tokenRes.ExpiresIn-60) * time.Second)
	return nil
}

// ErrSpotifyOwnedPlaylist is returned for playlists made by Spotify itself that
// can't be read at all. Since late 2024 the Web API answers 404 for every
// Spotify-made playlist; editorial ones (Top 50, Today's Top Hits...) are still
// readable through the public embed page, but personal ones (Daily Mix,
// Discover Weekly, Release Radar, Top Songs/Wrapped) only exist when logged in.
var ErrSpotifyOwnedPlaylist = errors.New("this is a personal playlist made by Spotify (Daily Mix, Discover Weekly, Release Radar, Top Songs), and Spotify doesn't share its songs with bots. Add the songs to a playlist of your own and use that link instead")

// Endpoints, variables so tests can point them at a local server.
var (
	apiBase   = "https://api.spotify.com/v1"
	tokenURL  = "https://accounts.spotify.com/api/token"
	embedBase = "https://open.spotify.com/embed"
)

// nextDataRe finds the JSON the embed page renders from.
var nextDataRe = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__"[^>]*>(.*?)</script>`)

// getEmbedPlaylistTracks reads a playlist's track list from Spotify's public
// embed page. It is a fallback for playlists the Web API refuses: unofficial,
// so it can break whenever Spotify changes the page, and it only sees what a
// logged-out visitor sees (about the first 50-100 tracks).
func (c *Client) getEmbedPlaylistTracks(playlistID string, maxTracks int) ([]SpotifyTrack, error) {
	req, err := http.NewRequest("GET", embedBase+"/playlist/"+url.PathEscape(playlistID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("spotify embed page returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}

	m := nextDataRe.FindSubmatch(body)
	if m == nil {
		return nil, fmt.Errorf("spotify embed page layout changed (no __NEXT_DATA__)")
	}
	var data struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							TrackList []struct {
								Title    string `json:"title"`
								Subtitle string `json:"subtitle"` // artists, comma separated
							} `json:"trackList"`
						} `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(m[1], &data); err != nil {
		return nil, fmt.Errorf("spotify embed page layout changed: %w", err)
	}

	var tracks []SpotifyTrack
	for _, t := range data.Props.PageProps.State.Data.Entity.TrackList {
		if t.Title == "" {
			continue
		}
		artist := strings.TrimSpace(strings.Split(t.Subtitle, ",")[0])
		tracks = append(tracks, SpotifyTrack{Name: t.Title, Artist: artist})
		if len(tracks) >= maxTracks {
			break
		}
	}
	return tracks, nil
}

// spotifyOwnedPrefix starts the IDs of playlists Spotify generates or curates.
const spotifyOwnedPrefix = "37i9dQZ"

// APIError is an error response from the Spotify Web API.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Spotify API error %d: %s", e.Status, e.Message)
}

// getJSON GETs a Web API endpoint and decodes the body into out. Error
// responses become errors instead of decoding into an empty result.
func (c *Client) getJSON(endpoint string, out interface{}) error {
	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return err
	}
	c.mu.RLock()
	req.Header.Set("Authorization", "Bearer "+c.accessToken)
	c.mu.RUnlock()

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var apiErr struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&apiErr)
		msg := apiErr.Error.Message
		if msg == "" {
			msg = resp.Status
		}
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) IsEnabled() bool {
	return c != nil && c.clientID != "" && c.clientSecret != ""
}

func ExtractID(spotifyURL, itemType string) string {
	parts := strings.Split(spotifyURL, "/"+itemType+"/")
	if len(parts) < 2 {
		return ""
	}
	id := strings.Split(parts[1], "?")[0]
	return strings.TrimSpace(id)
}

func (c *Client) GetTrack(spotifyURL string) (*SpotifyTrack, error) {
	if !c.IsEnabled() {
		return nil, fmt.Errorf("spotify client not configured")
	}

	trackID := ExtractID(spotifyURL, "track")
	if trackID == "" {
		return nil, fmt.Errorf("invalid spotify track url")
	}

	if err := c.authenticate(); err != nil {
		return nil, err
	}

	var result apiTrack
	if err := c.getJSON(apiBase+"/tracks/"+trackID, &result); err != nil {
		return nil, err
	}
	if result.Name == "" {
		return nil, fmt.Errorf("Spotify returned a track without a name")
	}

	artistName := "Unknown Artist"
	if len(result.Artists) > 0 {
		artistName = result.Artists[0].Name
	}

	return &SpotifyTrack{Name: result.Name, Artist: artistName}, nil
}

type apiTrack struct {
	Name    string `json:"name"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

// GetPlaylistTracks returns the tracks of a Spotify playlist or album URL.
func (c *Client) GetPlaylistTracks(spotifyURL string, maxTracks int) ([]SpotifyTrack, error) {
	if !c.IsEnabled() {
		return nil, fmt.Errorf("spotify client not configured")
	}
	if strings.Contains(spotifyURL, "/album/") {
		return c.getAlbumTracks(spotifyURL, maxTracks)
	}

	playlistID := ExtractID(spotifyURL, "playlist")
	if playlistID == "" {
		return nil, fmt.Errorf("invalid spotify playlist url")
	}
	if maxTracks <= 0 || maxTracks > 100 {
		maxTracks = 100 // API maximum per page
	}
	if err := c.authenticate(); err != nil {
		return nil, err
	}

	var result struct {
		Items []struct {
			Track *apiTrack `json:"track"`
		} `json:"items"`
	}
	endpoint := fmt.Sprintf("%s/playlists/%s/tracks?limit=%d", apiBase, playlistID, maxTracks)
	if err := c.getJSON(endpoint, &result); err != nil {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			return nil, err
		}
		// The API hides Spotify-made playlists (and private ones). Editorial
		// playlists are still listed on the public embed page.
		tracks, embedErr := c.getEmbedPlaylistTracks(playlistID, maxTracks)
		if embedErr == nil && len(tracks) > 0 {
			log.Printf("[INFO] [Spotify] Web API refused playlist %s; read %d tracks from the embed page", playlistID, len(tracks))
			return tracks, nil
		}
		if embedErr != nil {
			log.Printf("[WARN] [Spotify] Embed fallback failed for playlist %s: %v", playlistID, embedErr)
		}
		if strings.HasPrefix(playlistID, spotifyOwnedPrefix) {
			return nil, ErrSpotifyOwnedPlaylist
		}
		return nil, err
	}

	var items []apiTrack
	for _, item := range result.Items {
		if item.Track != nil { // removed or local-only tracks come back as null
			items = append(items, *item.Track)
		}
	}
	return toTracks(items)
}

func (c *Client) getAlbumTracks(spotifyURL string, maxTracks int) ([]SpotifyTrack, error) {
	albumID := ExtractID(spotifyURL, "album")
	if albumID == "" {
		return nil, fmt.Errorf("invalid spotify album url")
	}
	if maxTracks <= 0 || maxTracks > 50 {
		maxTracks = 50 // API maximum per page for albums
	}
	if err := c.authenticate(); err != nil {
		return nil, err
	}

	var result struct {
		Items []apiTrack `json:"items"`
	}
	endpoint := fmt.Sprintf("%s/albums/%s/tracks?limit=%d", apiBase, albumID, maxTracks)
	if err := c.getJSON(endpoint, &result); err != nil {
		return nil, err
	}
	return toTracks(result.Items)
}

func toTracks(items []apiTrack) ([]SpotifyTrack, error) {
	var tracks []SpotifyTrack
	for _, t := range items {
		if t.Name != "" && len(t.Artists) > 0 {
			tracks = append(tracks, SpotifyTrack{Name: t.Name, Artist: t.Artists[0].Name})
		}
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("it has no playable tracks")
	}
	return tracks, nil
}
