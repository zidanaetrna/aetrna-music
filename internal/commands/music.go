package commands

import (
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"aetrna-music/internal/i18n"
	"aetrna-music/internal/music"

	"github.com/bwmarrin/discordgo"
)

type YtdlpSearchResult struct {
	Entries []struct {
		ID         string  `json:"id"`
		Title      string  `json:"title"`
		URL        string  `json:"url"`
		WebpageURL string  `json:"webpage_url"`
		Duration   float64 `json:"duration"`
		Thumbnail  string  `json:"thumbnail"`
		Uploader   string  `json:"uploader"`
	} `json:"entries"`

	ID         string  `json:"id"`
	Title      string  `json:"title"`
	URL        string  `json:"url"`
	WebpageURL string  `json:"webpage_url"`
	Duration   float64 `json:"duration"`
	Thumbnail  string  `json:"thumbnail"`
	Uploader   string  `json:"uploader"`
}

var ytdlpSemaphore = make(chan struct{}, 12)

func execYtdlpCmd(cmd *exec.Cmd) ([]byte, error) {
	ytdlpSemaphore <- struct{}{}
	defer func() { <-ytdlpSemaphore }()
	return cmd.Output()
}

func prepareYtdlpCmd(args ...string) *exec.Cmd {
	cmd := exec.Command("yt-dlp", args...)
	pathEnv := os.Getenv("PATH")
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("PATH=/opt/node22/bin:/usr/bin:/usr/local/bin:%s:/root/.deno/bin:/root/.local/bin", pathEnv),
		"HOME=/root",
	)
	return cmd
}

func sanitizeQuery(query string) string {
	query = strings.TrimSpace(query)
	if strings.Contains(query, "music.youtube.com") {
		query = strings.ReplaceAll(query, "music.youtube.com", "www.youtube.com")
	}
	return query
}

func SearchYouTube(query string, limit int, cookiesPath string, ytdlpClients string) ([]music.Song, error) {
	query = sanitizeQuery(query)
	log.Printf("[INFO] [SearchYouTube] Searching query: %s (limit: %d)", query, limit)

	targetQuery := query
	if !strings.HasPrefix(query, "http://") && !strings.HasPrefix(query, "https://") {
		targetQuery = fmt.Sprintf("ytsearch%d:%s", limit, query)
	}

	// Use --flat-playlist to fetch search metadata instantly without triggering n-sig format deciphering
	args := []string{
		"-4",
		"--flat-playlist",
		"--dump-single-json",
		"--no-warnings",
		"--geo-bypass",
		"--no-check-certificates",
		// Playlist links: don't page through thousands of entries we'd drop anyway
		"--playlist-end", strconv.Itoa(MaxPlaylistTracks),
	}

	if fi, err := os.Stat(cookiesPath); err == nil && fi.Size() > 100 {
		log.Printf("[INFO] [SearchYouTube] Found cookies file at: %s (size: %d bytes)", cookiesPath, fi.Size())
		args = append([]string{"--cookies", cookiesPath}, args...)
	} else {
		args = append(args, "--extractor-args", "youtube:player_client=ios,android")
	}

	args = append(args, targetQuery)

	cmd := prepareYtdlpCmd(args...)
	out, err := execYtdlpCmd(cmd)
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			log.Printf("[ERROR] [SearchYouTube] primary yt-dlp error: %v | Stderr: %s", err, string(exitErr.Stderr))
		} else {
			log.Printf("[ERROR] [SearchYouTube] primary yt-dlp error: %v", err)
		}
		return searchYouTubeFallback(query, limit, cookiesPath, ytdlpClients)
	}

	var res YtdlpSearchResult
	if err := json.Unmarshal(out, &res); err != nil {
		log.Printf("[ERROR] [SearchYouTube] json unmarshal error: %v | Raw Output: %s", err, string(out))
		return searchYouTubeFallback(query, limit, cookiesPath, ytdlpClients)
	}

	var songs []music.Song

	if len(res.Entries) > 0 {
		for _, entry := range res.Entries {
			songURL := entry.WebpageURL
			if songURL == "" {
				songURL = entry.URL
			}
			if songURL == "" && entry.ID != "" {
				songURL = "https://www.youtube.com/watch?v=" + entry.ID
			}

			songs = append(songs, music.Song{
				Title:     entry.Title,
				URL:       songURL,
				Duration:  int(entry.Duration),
				Thumbnail: entry.Thumbnail,
				Author:    entry.Uploader,
				VideoID:   entry.ID,
			})
		}
	} else if res.Title != "" {
		songURL := res.WebpageURL
		if songURL == "" {
			songURL = res.URL
		}
		if songURL == "" && res.ID != "" {
			songURL = "https://www.youtube.com/watch?v=" + res.ID
		}
		songs = append(songs, music.Song{
			Title:     res.Title,
			URL:       songURL,
			Duration:  int(res.Duration),
			Thumbnail: res.Thumbnail,
			Author:    res.Uploader,
			VideoID:   res.ID,
		})
	}

	if len(songs) == 0 {
		log.Printf("[WARN] [SearchYouTube] Primary search returned 0 songs, trying fallback...")
		return searchYouTubeFallback(query, limit, cookiesPath, ytdlpClients)
	}

	if !strings.HasPrefix(query, "http://") && !strings.HasPrefix(query, "https://") && len(songs) > 1 {
		scored := RankCandidates(query, songs)
		rankedSongs := make([]music.Song, len(scored))
		for i, sc := range scored {
			rankedSongs[i] = sc.Song
		}
		songs = rankedSongs
		log.Printf("[INFO] [SearchYouTube] Deterministically ranked %d candidates for query '%s' (top winner: '%s')", len(songs), query, songs[0].Title)
	} else {
		log.Printf("[INFO] [SearchYouTube] Primary search succeeded. Found %d songs for query '%s'", len(songs), query)
	}

	return songs, nil
}

func searchYouTubeFallback(query string, limit int, cookiesPath string, ytdlpClients string) ([]music.Song, error) {
	query = sanitizeQuery(query)
	log.Printf("[INFO] [SearchYouTubeFallback] Running fallback search for query: %s", query)
	targetQuery := query
	if !strings.HasPrefix(query, "http://") && !strings.HasPrefix(query, "https://") {
		targetQuery = fmt.Sprintf("ytsearch%d:%s", limit, query)
	}

	args := []string{
		"-4",
		"--default-search", "ytsearch",
		"--flat-playlist",
		"--dump-json",
		"--geo-bypass",
		"--no-check-certificates",
	}

	if fi, err := os.Stat(cookiesPath); err == nil && fi.Size() > 100 {
		log.Printf("[INFO] [SearchYouTubeFallback] Found cookies file at: %s (size: %d bytes)", cookiesPath, fi.Size())
		args = append([]string{"--cookies", cookiesPath}, args...)
	} else {
		args = append(args, "--extractor-args", "youtube:player_client=ios,android")
	}

	args = append(args, targetQuery)

	cmd := prepareYtdlpCmd(args...)
	out, err := execYtdlpCmd(cmd)
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			log.Printf("[ERROR] [SearchYouTubeFallback] error: %v | Stderr: %s", err, string(exitErr.Stderr))
		} else {
			log.Printf("[ERROR] [SearchYouTubeFallback] error: %v", err)
		}
		return nil, err
	}

	lines := splitJSONLines(out)
	var songs []music.Song

	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		var item struct {
			ID         string  `json:"id"`
			Title      string  `json:"title"`
			WebpageURL string  `json:"webpage_url"`
			URL        string  `json:"url"`
			Duration   float64 `json:"duration"`
			Thumbnail  string  `json:"thumbnail"`
			Uploader   string  `json:"uploader"`
		}
		if err := json.Unmarshal(line, &item); err == nil && item.Title != "" {
			songURL := item.WebpageURL
			if songURL == "" {
				songURL = item.URL
			}
			if songURL == "" && item.ID != "" {
				songURL = "https://www.youtube.com/watch?v=" + item.ID
			}

			songs = append(songs, music.Song{
				Title:     item.Title,
				URL:       songURL,
				Duration:  int(item.Duration),
				Thumbnail: item.Thumbnail,
				Author:    item.Uploader,
				VideoID:   item.ID,
			})
		}
	}

	log.Printf("[INFO] [SearchYouTubeFallback] Fallback search finished. Found %d songs.", len(songs))
	return songs, nil
}

func splitJSONLines(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			lines = append(lines, data[start:i])
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, data[start:])
	}
	return lines
}

func (h *Handler) HandlePlay(s *discordgo.Session, i *discordgo.InteractionCreate, query string) {
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})

	lang := h.GetGuildLang(i.GuildID)

	voiceState, err := getVoiceState(s, i.GuildID, i.Member.User.ID)
	if err != nil || voiceState == nil {
		_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content: i18n.Globali18n.T(lang, "must_join_voice"),
		})
		return
	}

	queue := h.store.Get(i.GuildID)

	songs, err := SearchYouTube(query, 5, h.cfg.CookiesPath, h.cfg.YtdlpClients)
	if err != nil || len(songs) == 0 {
		log.Printf("[WARN] [HandlePlay] Search returned 0 songs for query '%s'. Err: %v", query, err)
		_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content: i18n.Globali18n.T(lang, "song_not_found"),
		})
		return
	}

	song := songs[0]
	song.RequestedBy = i.Member.User.ID
	song.ChannelID = voiceState.ChannelID

	queue.AddSong(song)
	queue.VoiceChannelID = voiceState.ChannelID

	queue.EnsurePlaying()

	embed := CreateNowPlayingEmbed(&song, queue, lang)
	components := CreateControlButtons(queue.IsPaused, lang)

	_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
		Embeds:     []*discordgo.MessageEmbed{embed},
		Components: components,
	})
}


func (h *Handler) HandleSearch(s *discordgo.Session, i *discordgo.InteractionCreate, query string) {
	lang := h.GetGuildLang(i.GuildID)

	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})

	songs, err := SearchYouTube(query, 5, h.cfg.CookiesPath, h.cfg.YtdlpClients)
	if err != nil || len(songs) == 0 {
		_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content: i18n.Globali18n.T(lang, "search_no_results"),
		})
		return
	}

	var selectOptions []discordgo.SelectMenuOption
	desc := ""

	for idx, song := range songs {
		desc += fmt.Sprintf("**%d.** %s — `%s`\n", idx+1, song.Title, music.FormatDuration(song.Duration))
		label := fmt.Sprintf("%d. %s", idx+1, song.Title)
		if len(label) > 100 {
			label = label[:97] + "..."
		}
		descLabel := fmt.Sprintf("%s • %s", song.Author, music.FormatDuration(song.Duration))
		if len(descLabel) > 100 {
			descLabel = descLabel[:97] + "..."
		}
		selectOptions = append(selectOptions, discordgo.SelectMenuOption{
			Label:       label,
			Value:       song.URL,
			Description: descLabel,
			Emoji:       &discordgo.ComponentEmoji{Name: "🎵"},
		})
	}

	embed := &discordgo.MessageEmbed{
		Title:       i18n.Globali18n.T(lang, "search_results_title", query),
		Description: desc,
		Color:       0x0099FF,
	}

	selectMenu := discordgo.ActionsRow{
		Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{
				CustomID:    "select_search_track",
				Placeholder: i18n.Globali18n.T(lang, "search_select_placeholder"),
				Options:     selectOptions,
			},
		},
	}

	_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
		Embeds:     []*discordgo.MessageEmbed{embed},
		Components: []discordgo.MessageComponent{selectMenu},
	})
}

func getVoiceState(s *discordgo.Session, guildID, userID string) (*discordgo.VoiceState, error) {
	guild, err := s.State.Guild(guildID)
	if err != nil {
		return nil, err
	}
	for _, vs := range guild.VoiceStates {
		if vs.UserID == userID {
			return vs, nil
		}
	}
	return nil, fmt.Errorf("user not in voice channel")
}

func GetStreamURL(query string, cookiesPath string, ytdlpClients string) (string, error) {
	query = sanitizeQuery(query)
	userAgent := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36"

	target := query
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "ytsearch:") {
		target = "ytsearch1:" + target
	}

	cookiesValid := false
	if fi, err := os.Stat(cookiesPath); err == nil && fi.Size() > 100 {
		cookiesValid = true
	}

	args := []string{
		"-4",
		"--no-cache-dir",
		"--js-runtimes", "node",
		"-f", "bestaudio/best",
		"--no-playlist",
		"--geo-bypass",
		"--no-check-certificates",
		"--no-warnings",
		"--user-agent", userAgent,
	}

	if cookiesValid {
		log.Printf("[INFO] [GetStreamURL] Valid cookies found — using default extractor with cookies session")
		args = append([]string{"--cookies", cookiesPath}, args...)
	} else {
		// When running without cookies, use ios,android to bypass login checks
		log.Printf("[INFO] [GetStreamURL] No cookies found — using player_client=ios,android bypass")
		args = append(args, "--extractor-args", "youtube:player_client=ios,android")
	}

	args = append(args, "-g", target)

	start := time.Now()
	cmd := prepareYtdlpCmd(args...)
	log.Printf("[DEBUG] [GetStreamURL] Executing yt-dlp with args: %v", args)

	out, err := execYtdlpCmd(cmd)
	elapsed := time.Since(start)
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			log.Printf("[ERROR] [GetStreamURL] Primary yt-dlp failed after %v: %v | Stderr: %s", elapsed, err, string(exitErr.Stderr))
		} else {
			log.Printf("[ERROR] [GetStreamURL] Primary yt-dlp failed after %v: %v", elapsed, err)
		}

		// Fallback Retry Machine: Retry with safe player_client pools ("ios,android", then "android")
		fallbacks := []string{"ios,android", "android"}
		for _, fbClient := range fallbacks {
			if fbClient == ytdlpClients {
				continue
			}
			log.Printf("[INFO] [GetStreamURL] Retrying yt-dlp stream extraction with fallback player_client=%s", fbClient)
			fbArgs := make([]string, len(args))
			copy(fbArgs, args)
			for idx, arg := range fbArgs {
				if strings.HasPrefix(arg, "--extractor-args") && idx+1 < len(fbArgs) {
					fbArgs[idx+1] = fmt.Sprintf("youtube:player_client=%s", fbClient)
				}
			}
			fbCmd := prepareYtdlpCmd(fbArgs...)
			fbOut, fbErr := execYtdlpCmd(fbCmd)
			if fbErr == nil && len(fbOut) > 0 {
				out = fbOut
				err = nil
				log.Printf("[INFO] [GetStreamURL] Fallback player_client=%s succeeded!", fbClient)
				break
			}
		}

		if err != nil {
			return "", err
		}
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var validLines []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" {
			validLines = append(validLines, l)
		}
	}
	if len(validLines) == 0 {
		return "", fmt.Errorf("yt-dlp returned empty URL")
	}

	// Select audio stream URL if yt-dlp outputs video + audio URLs
	streamURL := validLines[len(validLines)-1]
	for _, l := range validLines {
		if strings.Contains(l, "mime=audio") || strings.Contains(l, "audio") {
			streamURL = l
			break
		}
	}

	// Deep parameter analysis for diagnostic logging
	if parsedURL, err := url.Parse(streamURL); err == nil {
		qp := parsedURL.Query()
		log.Printf("[DEBUG] [GetStreamURL] Resolved in %v | Client(c)=%s | IP=%s | iTag=%s | Mime=%s | Expire=%s | Host=%s",
			elapsed, qp.Get("c"), qp.Get("ip"), qp.Get("itag"), qp.Get("mime"), qp.Get("expire"), parsedURL.Host)
	}

	music.GlobalStreamCache.Set(query, streamURL)
	return streamURL, nil
}
