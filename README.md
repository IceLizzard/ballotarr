# Ballotarr

Picks five films a week for your household to vote on, based on what you've
watched in Jellyfin. It runs the vote in Discord, then requests the winner
through Seerr. The only thing it changes in your media stack is that one request.

## The week

- **Monday 19:00** posts five films and a poll. Tick as many as you like.
- **Wednesday 20:00** closes the poll, announces the winner and requests it
  if you don't own it.
- **Thursday 20:00** warns you if it hasn't arrived and names a backup you own.
- **Friday 17:00** says the film is ready, with a link, or suggests the backup.

A tie goes to whoever has gone longest without a film they voted for. If that's
equal too, it's a coin toss. Films that lose rest for 8 weeks, or 16 if nobody
voted for them. Times follow the `TZ` variable.

## The five slots

| Slot | How it's chosen |
| --- | --- |
| Because you watched | Close to one of your five most recent films, which take turns |
| Safe bet | Best overall match you don't own, rated 7.0 or more |
| Already on the shelf | Best match you own and haven't finished |
| Side step | Has a genre you like, in a language, era or genre you rarely watch |
| Wildcard | Well rated, with none of your top three genres |

A film counts as watched if Jellyfin ticked it, or if it was on for 45 minutes.
Sequels are skipped until you've watched the earlier films.

## Run it

You need Jellyfin, Seerr connected to Radarr, and a [Discord bot](#discord-bot).

```yaml
services:
  ballotarr:
    image: ghcr.io/icelizzard/ballotarr:v0.1.0
    restart: unless-stopped
    environment:
      TZ: Europe/London
      BALLOTARR_JELLYFIN_API_KEY: ${BALLOTARR_JELLYFIN_API_KEY}
      BALLOTARR_JELLYFIN_PUBLIC_URL: https://jellyfin.example.com
      BALLOTARR_SEERR_API_KEY: ${BALLOTARR_SEERR_API_KEY}
      BALLOTARR_DISCORD_TOKEN: ${BALLOTARR_DISCORD_TOKEN}
      BALLOTARR_DISCORD_CHANNEL_ID: ${BALLOTARR_DISCORD_CHANNEL_ID}
    volumes:
      - ballotarr:/data

volumes:
  ballotarr:
```

It opens no ports. Each week's votes and progress are in `/data/ballotarr.json`,
so back that file up if you care about the tie-break history.

Jellyfin API keys have full admin access. Ballotarr only reads with it, but
treat the key like a password.

## Settings

| Variable | Default |
| --- | --- |
| `BALLOTARR_JELLYFIN_URL` | `http://jellyfin:8096` |
| `BALLOTARR_JELLYFIN_API_KEY` | required, unless you pass `-snapshot` |
| `BALLOTARR_JELLYFIN_PUBLIC_URL` | none, so messages have no link |
| `BALLOTARR_SEERR_URL` | `http://jellyseerr:5055` |
| `BALLOTARR_SEERR_API_KEY` | required |
| `BALLOTARR_DISCORD_TOKEN` | required for polls |
| `BALLOTARR_DISCORD_CHANNEL_ID` | required for polls |
| `BALLOTARR_STATE` | `/data/ballotarr.json` |

## Commands

```bash
./dev.sh go build -o bin/ballotarr ./cmd/ballotarr
./bin/ballotarr preview -weeks 4      # show picks, post nothing
./bin/ballotarr test-poll -minutes 5  # one short poll, saves nothing
./bin/ballotarr test-download -film 98  # request one film, for real
./bin/ballotarr run                   # the real weekly polls
```

## Discord bot

The bot needs View Channels, Send Messages, Embed Links, Read Message History
and Create Polls, which is permission number `562949953506304`. It needs no
privileged intents.

## Development

You only need Docker. `./dev.sh` runs Go in a container:

```bash
./dev.sh go vet ./...
./dev.sh go test ./...
```
