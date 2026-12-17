# Jeopardy

A Jeopardy game for parties, at <https://jeopardy.msng.to> on the LAN. Guests
join the Wi-Fi, scan the QR code on the TV, pick a name and a team, and their
phone becomes the buzzer. Presenters run the game from `/presenter`.

| Page | Who | Login |
|---|---|---|
| `/` | Contestants' phones: the clue, the buzzer, wagers, Final Jeopardy drawing | None; a token in local storage |
| `/tv` | The TV: lobby with QR code, board, clues, sounds | None; shows no answers until they are revealed |
| `/presenter` | Presenters: the game, teams, board editor, media, settings | Authelia, `jeopardy-admins` or `full-admin` |

The server (`files/server`, Go) holds the whole game in memory under one lock
and saves it to `/data/state.json` at most every 200 ms and on shutdown.
Uploaded media live in `/data/media`. Every change pushes each WebSocket client
a full view built for its role, so a phone or TV never receives a correct
response, a hidden category or a Daily Double location before it is shown.

## Exposure

One HTTPRoute on the internal gateway (`websecure`) splits the hostname by path:

- `/presenter` and `/oauth2` go to a dedicated oauth2-proxy, which forwards to
  the server's **admin listener** (8081) with the presenter's identity headers.
- Everything else goes to the **public listener** (8080), which has no
  presenter routes at all.

The NetworkPolicy admits only this release's oauth2-proxy to 8081, because the
admin listener trusts `X-Forwarded-Preferred-Username`. The server makes no
outbound connections.

Phones must resolve `jeopardy.msng.to` through the LAN's DNS and reach the
internal VIP. Phones using Private DNS, DNS over HTTPS or iCloud Private Relay
may not, so turn those off, or use the guest network only if it can reach
10.69.80.100.

## Buzzing

Presenters open the buzzers when they finish reading. A buzz before that, or
one aimed at an earlier opening, locks that player out for `EarlyPenaltyMs`
(the phone shows "Too early!").

Wi-Fi latency differs a lot between phones, so the server doesn't rank by
arrival alone. Each phone reports its reaction time, measured from when the
"open" message reached it. The server ranks each buzz by
`max(reaction, elapsed - (rtt + slack))`, where `rtt` is the worst of the
phone's last five pings. A phone can't claim a reaction faster than its
measured network delay allows. A settle window (`SettleMs`) after the first
buzz collects buzzes still in flight. Turn `Compensate` off in Settings to rank
by arrival only.

Every team that buzzes joins the queue, ranked by its fastest player. A wrong
answer passes to the next team in line. When nobody is left, the buzzers
reopen for the teams that haven't answered. Judging and revealing the answer
are separate buttons, so a misjudged answer can be undone (`Undo`) without
ending the clue for everyone else.

## Clue types

- **Text**, or an **image, video or sound** with optional text.
- **Series** (for example "Slop or not?"): one value with several examples,
  one per team. A wrong answer moves to the next example, with the buzzers
  closed until the presenter opens them again.
- **Daily Double**: the team in control, or one the presenter picks, wagers up
  to their score or the round's top value. It can play an intro video recorded
  for it before the wager.
- **Final Jeopardy**: teams wager during the category, then draw their
  response together on a shared pad while the 30-second think music plays.
  Presenters reveal and judge each team, lowest score first.

## Sounds

Sounds play only on the TV, which needs one click after loading to allow
audio. The built-in cues are synthesized originals. Upload a file for any slot
on the Media & sounds tab to replace one.

## Fixing things mid-game

Everything below is on the presenter's Teams & players or Game tab.

| Problem | Fix |
|---|---|
| Someone switched phones or browsers | They type their name again and confirm "that's me". The old device is signed out. |
| One person has two names | Player menu → "Same person as…" merges the two into one player, keeping both devices signed in. |
| Two teams should be one | Team actions → Merge moves the players, and optionally the score, into the other team. |
| A wrong judgment | Undo restores the score, the queue, the example and control. |
| A clue went badly | Cancel clue removes its scores and returns it to the board. |
| A score is wrong | Adjust the score, or delete the entry from the ledger. |
| A troublemaker | Sign out the player, or remove them. Lock teams on the Teams & players tab. |
| The TV is stuck | Media & sounds → Reload TVs. |

Several presenters can be signed in at once. Presenter actions that depend on
the game's state, such as judging a team or opening a clue, carry what the
presenter saw, so a second presenter's late click on the same judgment is
refused rather than applied twice.

## Operations

- Add presenters to the `jeopardy-admins` group in LLDAP.
- The board, teams and scores survive restarts. Board editor → Export saves a
  board as JSON for the next party, and Import loads one.
- `WEB_DIR=files/server/web` serves the pages from disk instead of the binary,
  for development.

## Image

Released as `ghcr.io/teekennedy/k8s-homelab:jeopardy-<version>` from
`files/server` by `files/server/cliff.toml`.
