# Impostor

A party game you play out loud against AI models, in your browser. Everyone is told a secret word except one player, the impostor, who only knows the category. Give a clue, argue, and vote out the liar. Play alone against the AIs, or send friends a link and they take the AIs' seats.

There is also a [terminal version](#in-the-terminal), where you can watch the models play each other.

> **You need a Stream API key and secret to play.** The game runs on [Stream Agents](https://github.com/GetStream/stream-agents-go), which provides the AI models, the voices and the calls. That one key covers all of them, so you need no separate keys for OpenAI, Anthropic, Google or the others.

## Setup

You need:

- Go 1.26 or later, and `make`
- macOS or Linux. Windows has not been tried
- A Stream API key and secret: sign in to the [Stream dashboard](https://dashboard.getstream.io), create an app, and copy both from it
- Credit for AI models on that Stream app, as the games are paid from it

```sh
git clone https://github.com/guruwinder/impostor.git
cd impostor
cp .env.example .env        # then put your Stream key and secret in it
set -a; . ./.env; set +a    # the game reads the environment, not the file
make build
./impostor check            # one tiny question to each terminal model
```

`check` tests your key and the five terminal models. The browser game uses other models and voices, which are first tried when you start a game.

If something goes wrong:

- **`STREAM_API_KEY is not set`:** fill in `.env`, then run the `set -a` line again. Every new terminal needs it.
- **`HTTP 401`:** the key and secret do not belong together, or the secret has been replaced since. Copy both again from the dashboard.
- **`out of credit`:** add credit to your Stream app.

Keep the secret private: `.env` is ignored by git, and the secret is never sent to the browser.

**Games cost money.** Every turn is a call to a paid model, and voice games also pay for speech. Start with one game and check your Stream usage.

## Play in the browser

```sh
./impostor serve            # then open http://localhost:8080
```

If port 8080 is in use, pick another: `./impostor serve --addr localhost:8091`.

Create a room, type your name, take a seat and start. Allow the microphone, or type instead of talking. Headphones help.

1. **Clue.** Everyone gives a clue of 1 to 3 words: one each at the big table of nine, two at the quick table of five.
2. **Argue.** Accuse and defend. Press **Jump in** or the space bar to talk over anyone. At the end, every AI says who it votes for.
3. **Vote.** Everyone sees who voted for whom. Vote out the wrong player and the game goes on without them, with a new clue each.

The impostor wins by lasting until two players are left, or through four votes (three at the quick table). Catch them and everybody else wins. The AIs remember who voted for them, and sometimes hold a grudge.

Friends who open the room's link replace an AI each, up to nine people. Anyone else with the link can watch. A server holds five rooms at once, and restarting it closes them all.

### Letting friends in

Browsers only allow the microphone on `localhost` or over HTTPS, so friends need an HTTPS address.

- **From your computer:** with [Tailscale](https://tailscale.com/kb/1223/funnel), `tailscale funnel 8080` gives a public HTTPS address for as long as it runs (use the port your server is on). Create the room at that address, so that the link you copy works for friends. The tunnel must support server-sent events; Cloudflare's quick tunnels do not.
- **On a server:** use the `Dockerfile` on a host that keeps exactly **one** container always on, as rooms are kept in memory. Set `STREAM_API_KEY` and `STREAM_API_SECRET` there. Saved games are lost with the container. Hosts that stop a program after a few minutes, such as serverless functions, do not work. To try the container on your computer:

  ```sh
  docker build -t impostor .
  docker run --rm -p 8080:8080 --env-file .env impostor
  ```

**Anyone who can open the page can start games on your credit.** There is no login. The only limit is `--max-games`, 30 for each run of the server, so keep it low if the address is public.

### What is stored

- Speech is transcribed and sent to the AI models. Audio is not stored.
- Everything the players said is saved as text in `games/voice/` on the computer that runs the server, with every question to an AI and its answer. Tell your friends, and delete the folder when you like.
- The server adds a small agent config, `impostor-game-voice`, to your Stream app, so that the AI players stay on the call while they wait.

## In the terminal

Five models from different companies play two rounds of clues, two rounds of talk and one vote. Here the impostor also wins by guessing the word after being voted out. The models sit under made-up names, so nobody votes on a model's reputation.

| Command | What it does |
|---|---|
| `./impostor watch` | Plays one game between the models. The impostor stays hidden until the end, so you can guess too |
| `./impostor play` | Gives you one of the five seats. The models are not told |
| `./impostor replay <file>` | Shows a saved game again, without calling any model |
| `./impostor tournament` | Plays many games and prints a leaderboard |
| `./impostor leaderboard <folder>` | Builds the leaderboard again from saved games, and writes it there as `leaderboard.md` |
| `./impostor check` | Asks each model one tiny question |

Options go before the file:

- `watch`: `--seed N` fixes the seats, impostor and word, but not what the models say. `--party` plays the browser's rules and models, without sound
- `watch` and `replay`: `--spoilers` shows the impostor and the notes from the start, `--no-notes` never shows notes
- `play`: `--as impostor` or `--as crew` picks your role
- `tournament`: `--games N` is a multiple of the number of models, `--parallel P` is how many run at once, and `--party` works as above. No game starts once `--max-cost` (default $2) is spent, but games already running may go slightly over

Games are saved in `games/`, which git ignores. Those with `--party` go in `games/party/` and have a leaderboard of their own: `./impostor leaderboard games/party`.

The notes are a line each model writes for the audience when asked. They are not its real reasoning.

## Changing the game

- The words, rules and prompts are in `game.go`, and the argument's prompt is in `argue.go`
- The terminal models are in `models.go`. The browser's models and personalities are in `serve.go`, and their voices in `voice.go`
- The page is plain HTML, CSS and JavaScript in `web/`, with no build step

`make lint` and `make test` need no credentials and call no models.

## License

[Apache 2.0](LICENSE)
