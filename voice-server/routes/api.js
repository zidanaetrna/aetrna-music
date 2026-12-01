const express = require('express');
const {
    joinVoiceChannel, createAudioPlayer, createAudioResource,
    AudioPlayerStatus, VoiceConnectionStatus, entersState, StreamType
} = require('@discordjs/voice');
const { spawn } = require('child_process');
const http = require('http');

const { getFFmpegAudioFilter } = require('../audio/filters');

function createApiRouter(context) {
    const router = express.Router();
    const {
        connections, players, activeStreams, audioResources, playSessions,
        client, version, GO_IPC_PORT, INTERNAL_IPC_TOKEN, cleanupStreams
    } = context;

    function notifyBotTrackEnd(guildId, reason) {
        const data = JSON.stringify({ guildId: guildId, guild_id: guildId, reason: reason || 'finished' });
        const req = http.request(`http://127.0.0.1:${GO_IPC_PORT}/internal/track-end`, {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json',
                'Content-Length': Buffer.byteLength(data),
                'X-Internal-IPC-Token': INTERNAL_IPC_TOKEN,
            },
            timeout: 3000,
        }, (res) => {
            res.resume();
        });
        req.on('error', (err) => {
            console.error(`[ERROR] [VoiceServer] Failed to notify Go bot of track end for guild ${guildId}:`, err.message);
        });
        req.write(data);
        req.end();
    }

    // leaveGuild tears down playback and the voice connection, then tells Go the
    // connection is gone so it clears the queue instead of staying "playing".
    function leaveGuild(guildId) {
        // New session id so the dying player's Idle event is ignored
        playSessions.set(guildId, (playSessions.get(guildId) || 0) + 1);
        cleanupStreams(guildId);
        const player = players.get(guildId);
        if (player) { player.removeAllListeners(); try { player.stop(); } catch (_) {} players.delete(guildId); }
        const connection = connections.get(guildId);
        if (connection) { try { connection.destroy(); } catch (_) {} connections.delete(guildId); }
        notifyBotTrackEnd(guildId, 'disconnected');
    }
    router.leaveGuild = leaveGuild;

    router.get('/health', (req, res) => {
        res.json({ status: 'ok', version, activeConnections: connections.size });
    });

    router.post('/join-and-play', (req, res) => {
        const { guildId, channelId, streamUrl, songUrl, useYtdlp, cookiesPath, filter, volume = 1.0 } = req.body;
        // useYtdlp: let yt-dlp download the song and pipe it into ffmpeg. Used when
        // YouTube keeps rejecting direct stream URLs; yt-dlp's own downloader gets through.
        if (!guildId || !channelId || !(useYtdlp ? songUrl : streamUrl)) {
            return res.status(400).json({ error: 'Missing required parameters: guildId, channelId, streamUrl (or songUrl with useYtdlp)' });
        }

        const currentSessionId = (playSessions.get(guildId) || 0) + 1;
        playSessions.set(guildId, currentSessionId);
        cleanupStreams(guildId);
        res.json({ status: 'initiating', guildId, channelId, sessionId: currentSessionId });

        (async () => {
            try {
                let connection = connections.get(guildId);
                if (!connection || connection.state.status === VoiceConnectionStatus.Destroyed) {
                    console.log(`[INFO] [VoiceServer] Connecting to voice channel ${channelId} in guild ${guildId}...`);
                    connection = joinVoiceChannel({
                        channelId,
                        guildId,
                        adapterCreator: client.guilds.cache.get(guildId).voiceAdapterCreator,
                        selfDeaf: true,
                        selfMute: false,
                    });
                    connections.set(guildId, connection);

                    connection.on(VoiceConnectionStatus.Disconnected, async () => {
                        try {
                            await Promise.race([
                                entersState(connection, VoiceConnectionStatus.Signalling, 5000),
                                entersState(connection, VoiceConnectionStatus.Connecting, 5000),
                            ]);
                        } catch (e) {
                            console.warn(`[WARN] [VoiceServer] Connection lost in guild ${guildId}, cleaning up`);
                            leaveGuild(guildId);
                        }
                    });

                    await entersState(connection, VoiceConnectionStatus.Ready, 20_000);
                }

                if (playSessions.get(guildId) !== currentSessionId) return;

                let player = players.get(guildId);
                if (player) {
                    player.removeAllListeners();
                    try { player.stop(); } catch (e) {}
                }

                // The default maxMissedFrames is 5 (100ms): a single gap that long stops the
                // player. FFmpeg output arrives in bursts (googlevideo throttles to ~2x realtime,
                // loudnorm buffers 3s), so tracks went Idle ~300ms in and were reported as
                // playback_failed. Ride out gaps of up to 5s instead.
                player = createAudioPlayer({
                    behaviors: { maxMissedFrames: Math.round(5000 / 20) },
                });
                players.set(guildId, player);

                let streamPlaybackStartedAt = 0;
                let playRequestedAt = Date.now();
                let hasEnteredPlayingState = false;
                let bufferingIdleTimer = null;

                player.on(AudioPlayerStatus.Playing, () => {
                    hasEnteredPlayingState = true;
                    streamPlaybackStartedAt = Date.now();
                    if (bufferingIdleTimer) { clearTimeout(bufferingIdleTimer); bufferingIdleTimer = null; }
                    console.log(`[INFO] [VoiceServer] AudioPlayer entered Playing state for guild ${guildId}`);
                });

                player.on(AudioPlayerStatus.Idle, () => {
                    if (playSessions.get(guildId) !== currentSessionId) return;

                    // Idle during the initial network/FFmpeg buffering window (0-15s before Playing)
                    // may be transient. Don't drop it outright: if the player still hasn't reached
                    // Playing when the window closes, no further Idle will ever arrive, so report
                    // the failure then — otherwise the Go side waits forever in "playing".
                    const sinceRequest = Date.now() - playRequestedAt;
                    if (!hasEnteredPlayingState && sinceRequest < 15000) {
                        console.log(`[DEBUG] [VoiceServer] Premature Idle during buffering for guild ${guildId}, waiting for Playing...`);
                        if (!bufferingIdleTimer) {
                            bufferingIdleTimer = setTimeout(() => {
                                bufferingIdleTimer = null;
                                if (playSessions.get(guildId) !== currentSessionId || hasEnteredPlayingState) return;
                                if (player.state.status !== AudioPlayerStatus.Idle) return;
                                console.warn(`[WARN] [VoiceServer] Stream never started for guild ${guildId}, reporting playback_failed`);
                                cleanupStreams(guildId);
                                notifyBotTrackEnd(guildId, 'playback_failed');
                            }, 15000 - sinceRequest);
                        }
                        return;
                    }

                    const durationMs = streamPlaybackStartedAt > 0 ? (Date.now() - streamPlaybackStartedAt) : 0;
                    // Still running means the player starved, not that the stream actually ended
                    const ff = activeStreams.get(guildId)?.ffmpeg;
                    const ffmpegRunning = !!ff && ff.exitCode === null && ff.signalCode === null;
                    console.log(`[INFO] [VoiceServer] Track ended for guild ${guildId} (duration: ${durationMs}ms, ffmpeg still running: ${ffmpegRunning})`);
                    cleanupStreams(guildId);
                    if (!hasEnteredPlayingState || durationMs < 1500) {
                        notifyBotTrackEnd(guildId, 'playback_failed');
                    } else {
                        notifyBotTrackEnd(guildId, 'finished');
                    }
                });

                player.on('error', (err) => {
                    if (playSessions.get(guildId) !== currentSessionId) return;
                    console.error(`[ERROR] [VoiceServer] Player error in guild ${guildId}:`, err.message);
                    cleanupStreams(guildId);
                    notifyBotTrackEnd(guildId, 'error');
                });

                const audioFilter = getFFmpegAudioFilter(filter);
                const userAgent = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36';
                const headerStr = `Referer: https://www.youtube.com/\r\n`;

                let ytdlp = null;
                let inputArgs;
                if (useYtdlp) {
                    console.log(`[INFO] [VoiceServer] Starting yt-dlp piped stream for guild ${guildId}...`);
                    // --js-runtimes node: newer yt-dlp needs a JS runtime to solve YouTube's
                    // challenges; without one it drops every audio format and fails with
                    // "Requested format is not available". Same flag the Go side uses.
                    const ytdlpArgs = ['-4', '--no-cache-dir', '--no-playlist', '--no-warnings', '--quiet', '--js-runtimes', 'node', '-f', 'bestaudio/best', '-o', '-'];
                    if (cookiesPath) ytdlpArgs.push('--cookies', cookiesPath);
                    ytdlpArgs.push(songUrl);
                    ytdlp = spawn('yt-dlp', ytdlpArgs, { stdio: ['ignore', 'pipe', 'pipe'] });
                    ytdlp.stderr.on('data', (d) => {
                        const msg = d.toString().trim();
                        if (msg) console.error(`[yt-dlp ${guildId}] ${msg}`);
                    });
                    ytdlp.on('error', (err) => console.error(`[ERROR] [VoiceServer] Could not start yt-dlp for guild ${guildId}:`, err.message));
                    inputArgs = ['-i', 'pipe:0'];
                } else {
                    console.log(`[INFO] [VoiceServer] Starting direct FFmpeg stream for guild ${guildId}...`);
                    inputArgs = [
                        '-reconnect', '1', '-reconnect_streamed', '1', '-reconnect_delay_max', '5',
                        '-user_agent', userAgent,
                        '-headers', headerStr,
                        '-i', streamUrl,
                    ];
                }

                const ffmpeg = spawn('ffmpeg', [
                    ...inputArgs,
                    '-loglevel', 'warning',
                    '-af', audioFilter,
                    '-f', 's16le', '-ar', '48000', '-ac', '2', 'pipe:1'
                ], { stdio: [ytdlp ? 'pipe' : 'ignore', 'pipe', 'pipe'] });

                if (ffmpeg.stdin) ffmpeg.stdin.on('error', () => {});
                if (ytdlp) {
                    ytdlp.stdout.on('error', () => {});
                    ytdlp.stdout.pipe(ffmpeg.stdin);
                }
                activeStreams.set(guildId, { ffmpeg, ytdlp });

                ffmpeg.stderr.on('data', (d) => {
                    const msg = d.toString().trim();
                    if (msg) console.error(`[ffmpeg ${guildId}] ${msg}`);
                });

                ffmpeg.on('exit', (code, signal) => {
                    if (code !== 0 && code !== null && signal !== 'SIGKILL') {
                        console.error(`[WARN] [VoiceServer] FFmpeg process exited with code ${code} (signal: ${signal}) for guild ${guildId}`);
                    } else if (signal !== 'SIGKILL') {
                        console.log(`[INFO] [VoiceServer] FFmpeg process exited with code ${code} for guild ${guildId}`);
                    }
                });

                const resource = createAudioResource(ffmpeg.stdout, { inputType: StreamType.Raw, inlineVolume: true });
                resource.volume.setVolume(volume);
                audioResources.set(guildId, resource);

                connection.subscribe(player);
                player.play(resource);
            } catch (asyncErr) {
                if (playSessions.get(guildId) !== currentSessionId) return;
                console.error(`[ERROR] [VoiceServer] Async voice connection/playback failed for guild ${guildId}:`, asyncErr.message);
                cleanupStreams(guildId);
                // Don't reuse a connection that never became Ready on the next play
                const failedConn = connections.get(guildId);
                if (failedConn && failedConn.state.status !== VoiceConnectionStatus.Ready) {
                    try { failedConn.destroy(); } catch (_) {}
                    connections.delete(guildId);
                }
                notifyBotTrackEnd(guildId, 'connection_failed');
            }
        })();
    });

    router.post('/stop', (req, res) => {
        const { guildId } = req.body;
        // New session id: the stopped player's Idle event must not reach Go as a
        // track-end, or it could skip a song started right after /stop.
        playSessions.set(guildId, (playSessions.get(guildId) || 0) + 1);
        cleanupStreams(guildId);
        const player = players.get(guildId);
        if (player) { player.removeAllListeners(); player.stop(); players.delete(guildId); }
        const connection = connections.get(guildId);
        if (connection) { try { connection.destroy(); } catch (e) {} connections.delete(guildId); }
        res.json({ status: 'stopped', guildId });
    });

    // Stop the current stream but stay in the voice channel (e.g. the last
    // track was skipped and the bot waits for the idle timeout).
    router.post('/halt', (req, res) => {
        const { guildId } = req.body;
        playSessions.set(guildId, (playSessions.get(guildId) || 0) + 1);
        cleanupStreams(guildId);
        const player = players.get(guildId);
        if (player) { player.removeAllListeners(); try { player.stop(); } catch (e) {} players.delete(guildId); }
        res.json({ status: 'halted', guildId });
    });

    // How much audio has actually been sent to Discord for the current track.
    // Pauses and slow stream starts are reflected, unlike a wall-clock estimate.
    router.get('/position', (req, res) => {
        const guildId = req.query.guildId;
        const resource = audioResources.get(guildId);
        const player = players.get(guildId);
        if (!resource || !player) {
            return res.json({ guildId, active: false, positionMs: 0 });
        }
        res.json({
            guildId,
            active: true,
            playing: player.state.status === AudioPlayerStatus.Playing,
            positionMs: resource.playbackDuration,
        });
    });

    router.post('/pause', (req, res) => {
        const { guildId } = req.body;
        const player = players.get(guildId);
        if (player) { player.pause(); }
        res.json({ status: 'paused', guildId });
    });

    router.post('/resume', (req, res) => {
        const { guildId } = req.body;
        const player = players.get(guildId);
        if (player) { player.unpause(); }
        res.json({ status: 'resumed', guildId });
    });

    router.post('/volume', (req, res) => {
        const { guildId, volume } = req.body;
        const resource = audioResources.get(guildId);
        if (resource && resource.volume) {
            resource.volume.setVolume(volume);
        }
        res.json({ status: 'volume_set', guildId, volume });
    });

    return router;
}

module.exports = createApiRouter;
