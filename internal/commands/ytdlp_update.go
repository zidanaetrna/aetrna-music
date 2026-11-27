package commands

import (
	"context"
	"log"
	"os/exec"
	"strings"
	"time"
)

// ytdlpUpdateInterval is how often the bot asks yt-dlp to update itself.
// YouTube changes often enough that a yt-dlp a few weeks old starts failing
// with errors like "The page needs to be reloaded".
const ytdlpUpdateInterval = 24 * time.Hour

// StartYtdlpAutoUpdate runs "yt-dlp -U" now and then once a day, so the bot
// doesn't depend on a deploy to pick up YouTube fixes. Only the official
// release binary can update itself; for pip or package installs yt-dlp just
// prints how to update, which is logged.
func StartYtdlpAutoUpdate() {
	go func() {
		for {
			updateYtdlp()
			time.Sleep(ytdlpUpdateInterval)
		}
	}()
}

func updateYtdlp() {
	path, err := exec.LookPath("yt-dlp")
	if err != nil {
		log.Printf("[WARN] [YtdlpUpdate] yt-dlp not found in PATH: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// yt-dlp -U writes the new binary and renames it into place, so processes
	// already running keep the old one and nothing needs to wait.
	out, err := exec.CommandContext(ctx, path, "-U").CombinedOutput()

	msg := strings.TrimSpace(string(out))
	if err != nil {
		log.Printf("[WARN] [YtdlpUpdate] %s -U failed: %v | %s", path, err, msg)
		return
	}
	log.Printf("[INFO] [YtdlpUpdate] %s -U: %s", path, msg)
}
