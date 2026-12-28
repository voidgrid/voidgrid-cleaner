# voidgrid-cleaner

A small web app for removing media from a Plex library. Users ask to keep or
delete what they requested in Seerr, an admin approves, and the app removes it
through Radarr/Sonarr, Seerr and Plex in an order that stops it being
downloaded again. It can also turn disc images into episode files (see
[Disc images](#disc-images)). Status: release candidate (deletion is a dry run until you
turn it on).

## Deployment

Images: `ghcr.io/voidgrid/voidgrid-cleaner` and, only for disc images,
`ghcr.io/voidgrid/voidgrid-cleaner-converter`, both built by GitHub Actions on version
tags. `:beta` follows every tag, `:latest` only stable ones, and each tag
(e.g. `:v0.1.0-beta.1`) is fixed.

### Requirements

- **HTTPS in front.** Session cookies are always `Secure` and the Plex sign-in
  returns to `https://<host>/login/plex/callback`, so serve it through a
  reverse proxy with TLS, LAN users included. The proxy must pass the original
  `Host` header (most do by default).
- **Seerr, Plex, Radarr, Sonarr and Tautulli**, reachable from the container,
  with their API keys (one Radarr and one Sonarr). Tautulli needs version 2.18
  or newer: the key is sent in a header.
- A writable `/data` for the SQLite database. The image runs as uid/gid
  `1000:1000`, so the host directory must be writable by that user.
- Your media folders and every downloader's download folder mounted into the
  container (see [Mounts](#mounts)). Without them the app still deletes
  through Radarr, Sonarr and Plex, but the doctor can't check the disk and
  download folders aren't reported.
- Only for disc images: an Intel GPU with Quick Sync for the converter container.

### Settings

| Variable | Required | Default | Meaning |
| --- | --- | --- | --- |
| `VGC_SEERR_URL` | yes | | Seerr base URL as the container sees it, e.g. `http://seerr:5055` |
| `VGC_SEERR_API_KEY` | yes | | Seerr API key |
| `VGC_PLEX_URL` | yes | | Plex Media Server URL, e.g. `http://192.0.2.10:32400` |
| `VGC_PLEX_TOKEN` | yes | | The server owner's Plex token |
| `VGC_RADARR_URL` | yes | | Radarr URL, e.g. `http://radarr:7878` |
| `VGC_RADARR_API_KEY` | yes | | Radarr API key (Settings → General) |
| `VGC_SONARR_URL` | yes | | Sonarr URL, e.g. `http://sonarr:8989` |
| `VGC_SONARR_API_KEY` | yes | | Sonarr API key (Settings → General) |
| `VGC_TAUTULLI_URL` | yes | | Tautulli URL, e.g. `http://tautulli:8181` |
| `VGC_TAUTULLI_API_KEY` | yes | | Tautulli API key (Settings → Web Interface) |
| `VGC_DISCORD_BOT_TOKEN` | for live deletion | | Discord bot token |
| `VGC_DISCORD_PUBLIC_KEY` | for live deletion | | The Discord application's public key |
| `VGC_DISCORD_CHANNEL` | for live deletion | | Channel ID for notifications |
| `VGC_SEERR_DB` | no | | Turns on the doctor's "movie or show with no requester" section and its **assign** button. Set it to the path of Seerr's own SQLite file (`db.sqlite3`) **only if that file's folder is mounted into this container, writable**: shows are recorded straight into it. Unset, the section isn't there at all |
| `VGC_CONVERTER_URL` | no | | The disc converter, e.g. `http://converter:8791`. Turns on disc images |
| `VGC_TDARR_URL` | no | | Tdarr's web port, e.g. `http://tdarr:8265`. Turns on the doctor's Tdarr sections |
| `VGC_TDARR_API_KEY` | no | | Tdarr API key (Tools → API keys), only if its authentication is on |
| `VGC_PROWLARR_URL` | no | | Prowlarr's web port, e.g. `http://prowlarr:9696`. Turns on the doctor's switched-off indexers section; needs `VGC_PROWLARR_API_KEY` too |
| `VGC_PROWLARR_API_KEY` | no | | Prowlarr's API key (Settings → General), read-only use |
| `VGC_QBITTORRENT_URL` | no | | qBittorrent's Web UI, e.g. `http://qbittorrent:8080`. Turns on download cleanup for torrents; needs the two below |
| `VGC_QBITTORRENT_USERNAME` | no | | Web UI user |
| `VGC_QBITTORRENT_PASSWORD` | no | | Web UI password |
| `VGC_SABNZBD_URL` | no | | SABnzbd's web port, e.g. `http://sabnzbd:8080`. Turns on download cleanup for NZBs; needs the two below |
| `VGC_SABNZBD_API_KEY` | no | | SABnzbd's API key (Config → General), not the NZB key |
| `VGC_SABNZBD_COMPLETE_DIR` | no | | SABnzbd's completed folder **as mounted into this container, writable** |
| `VGC_SABNZBD_REMOTE_DIR` | no | the above | SABnzbd's own path for that folder, only if it differs |
| `VGC_DISCORD_ADMIN_CHANNEL` | no | | Channel ID for tech alerts: both daily digest posts, unlinked Add me notices and stuck downloads with their buttons |
| `VGC_DELETE_LIVE` | no | `false` | `true` really deletes; anything else is a dry run |
| `TZ` | no | `UTC` | Time zone for times on screen and the delete window, e.g. `Etc/UTC` |
| `VGC_LISTEN_ADDR` | no | `0.0.0.0:8790` | Address the app listens on |
| `VGC_DB_PATH` | no | `/data/voidgrid-cleaner.db` | SQLite database file |

### Compose

Pick the example that matches what you want:

| Example | What it runs |
| --- | --- |
| [`examples/compose.yaml`](examples/compose.yaml) | voidgrid-cleaner alone, without disc images |
| [`examples/compose.with-converter.yaml`](examples/compose.with-converter.yaml) | voidgrid-cleaner and the disc converter in one file |
| [`examples/split/cleaner/compose.yaml`](examples/split/cleaner/compose.yaml) and [`examples/split/converter/compose.yaml`](examples/split/converter/compose.yaml) | the same two as separate stacks |

Put voidgrid-cleaner on the same Docker network as Seerr so `VGC_SEERR_URL` can
use Seerr's container name, and route the proxy to port `8790`. The separate
stacks reach each other over a network you create once:
`docker network create --internal voidgrid-converter`.
Both images have a healthcheck on `/healthz`.

### Mounts

Radarr, Sonarr and Plex tell the app where things are by path. For it to look
at those paths itself, mount them into the container:

- **Media folders, read-write, at the same path** Radarr, Sonarr and Plex use,
  e.g. `/srv/media:/srv/media`. The doctor checks them for empty folders, stray
  files and the like, and changes them only in paths you tick as managed.
- **Every downloader's download folder, read-only, at the same path** the
  downloader and Radarr and Sonarr use, e.g. `/srv/torrents:/srv/torrents:ro`.
  Their size is reported under **settings** and in the tech digest, next to
  the disk they're on, so you can see what seeding or a stuck import is using.
  A download folder on a disk with no library is reported on its own. Leave
  one out if you don't need it reported; dismiss its warning on the doctor page.

The **settings** page lists every path the services use, with whether this
app can see it, write it, and whether it's verified: a file the services list
really exists there. An empty mountpoint fails that, so a missing mount never
makes a library look empty. If you can't mount a path at the same place, put
where it is mounted under **mounted here at**, e.g. `/data/media` mounted at
`/media`; that covers everything under it, and saving starts a check. Paths
that aren't mounted or aren't verified show as a warning above that list.

Radarr and Sonarr report free space themselves, so space-based deletion works
on every disk without any of these mounts.

### Sync

Every hour the app copies Seerr users and requests, the Plex movie and show
libraries (movies matched to Radarr by the folder their file is in, else by
TMDB ID; shows to Sonarr by TVDB ID, else by folder) and new
Tautulli history into its database; once a day it re-reads all of Tautulli's
history, so plays deleted there drop out. Admins see each source's last result,
errors and anything that didn't match on the **sync** page, and can start a
sync there. It only reads; nothing is changed in any service.

### Libraries

Every Plex movie and show library gets a tab; music and photo libraries are
never handled. Admins can ignore a library on the **libraries** page: it loses
its tab and nothing in it can be deleted. Items that Radarr and Sonarr don't
manage are deleted through Plex alone, which needs **Allow media deletion** on
in Plex's settings. Every show belongs in Sonarr and every movie in Radarr: one
in a root folder they don't track shows on the doctor page as an untracked
folder you can add, and one outside every root folder is reported so you can
move it.

### Statuses and filters

Each item is normal, keep or space-based; shows can also be ephemeral. Admins
set this in the item's details. Each library tab can filter by status, age, size
(at least N GB), never watched, how long since anyone watched (days, weeks or
months) and whether a requester has watched it, hasn't, or hasn't while someone
else has. Admins can also filter by who requested it (or nobody) and by who
watched it, or didn't. Filters combine with each other and with the sort order.

### Labels and collections

Admins can see and change Plex labels (what Plex calls tags) and collections from the library.
Tick cards, then use the bar above them to add or remove a label, put the ticked items in a
collection or take them out, or put them in a new one; "tick all shown" ticks everything the
current search and filters show, and labels and collections are filters too. An item's details
list its labels and collections, each with a button to remove it, and a box to add a label. The
**labels** page lists every label per library with how many items carry it and can rename one or
remove it from all of them; renaming adds the new name to each item before the old one comes off,
and a name the library already has is merged into. The **collections** page lists every collection
and can rename one (smart ones too) or delete one, which removes only the collection: its movies
and shows stay in the library.

Changes go to Plex first and are copied here after, and the sync re-reads them from Plex, so a
change made in Plex shows up at the next sync. Plex keeps a label's name after its last item
loses it and has no call to delete the name, so an unused label stays in the list with a count of
0. Smart collections build themselves from a filter, so items can't be added to or removed from
them by hand, though they can be deleted. Label names can't hold a comma, and Plex matches
them without regard to case. Removing a label doesn't remove overlay artwork already baked into
posters by another tool.

### Plex accounts

Requester-watched needs to know which Plex account is whose. Seerr knows this
for Plex users; for everyone else, admins link accounts on the **users** page,
which lists each Plex account in Tautulli's or Plex's history that Seerr doesn't link to
anyone. One person can have several accounts. Everything played on a linked
account counts as that person, so leave shared accounts unlinked. Links don't
affect sign-in.

### Space-based items

Every hour the app asks Radarr and Sonarr how full each disk is, and works out
each item's disk from its path. Each disk has a range on the **settings**
page: a start (default 75%, about where filesystems start to slow down) and a
floor (default 70%). When a disk reaches its start, enough on it is scheduled
for deletion to bring it down to its floor: its space-based items first, oldest
watched first, then never-watched ones; if those aren't enough, the longest
unwatched of everything else that isn't kept or ephemeral. Deletions already on
their way count. Each goes through the usual notice and delay, so anything can
still be kept. A deletion that's cancelled or fails isn't tried again until the
item's status is set again. Items Radarr and Sonarr don't manage are never
picked, because nothing says which disk they're on.

### Doctor

The **doctor** page lists where Plex, Radarr, Sonarr, Seerr and the disk disagree: wrong or questionable Plex matches, release
names as titles, untracked folders, stale requests, files off the naming scheme, and more. It runs after each sync. A service
that can't be reached only skips the checks that need it, and their last results stay. Dismiss anything you've decided is
fine, and it stays dismissed, with two exceptions: a show's missing episodes come back when another episode
goes missing, and a Radarr or
Sonarr warning comes back when what it says changes. If a managed path isn't verified, such as a missing
mount, what the disk
checks found under it stays as it was until it's back; other paths are checked as usual. Each section has its
own **preview ticked fixes** and **dismiss ticked** buttons.

Entries with a checkbox can be fixed from here: wrong and questionable Plex matches, release names as titles, and a library's
**Prefer local metadata** setting, which is how those titles happen. If Plex's match is right and only the
name is wrong, the
fix is a metadata refresh, not a rematch. Radarr and Sonarr issues can be fixed too: renaming files to match
your format, adding
an untracked folder (unmonitored, with no search, so nothing downloads) or, for a show folder with no video in
it, removing it
instead, importing a file Radarr won't accept with a quality you
pick, and stopping Radarr leaving empty folders. On managed paths it can also remove empty folders and delete
stray files, and it
can clear stale Seerr requests. Movies and shows nobody requested have no checkbox: pick a Seerr user from the
list and press **assign** to make a request in their name. A movie goes through Seerr's request API and is
approved there; a movie already on disk is completed by Seerr itself and Radarr isn't touched. A show is
written straight into Seerr's database (`VGC_SEERR_DB`) instead, because Seerr's API would approve the
request, which makes it re-monitor the show's unmonitored episodes and search, so Seerr never acts on a show's
request: nothing is sent to Sonarr, no episode is re-monitored, no search runs and no notification goes out,
and it doesn't use the user's request quota. It only covers what Radarr or Sonarr already have: a movie on
disk or monitored, and a show's seasons with files or monitored. Anything else is refused, as is a show Seerr
has no record of or one that already holds a request. Rows that can be fixed also have a **fix** button for
that one entry. Missing items offer search, stop monitoring or remove; removing never touches a file. A movie
TMDb
removed can be taken out of Radarr, keeping its file, and other Radarr and Sonarr warnings link to their help
page. Stray files are gone for good; until `VGC_DELETE_LIVE=true`, that fix and removing a show folder only
report what they would delete. Every other fix is real whatever that setting says. Tick them and press
**preview** to see exactly what would change; nothing
happens until you press **apply**. Fixes run one at a time in the background, are checked afterwards, and skip
anything being
deleted.

It needs to see your media to check the disk; see [Mounts](#mounts). The doctor looks only inside paths you've ticked as
managed and that are verified. A path a service uses and this app can't see is reported, and you can dismiss it if it isn't
needed.

With `VGC_TDARR_URL` set, the doctor also lists the files whose Tdarr transcode or health check failed, each with a short
reason from the job report: the flow step, if there was one, and the error. Its fix is **requeue**: the file goes back in
Tdarr's queue and runs again with your flows as they are now. If it fails again it comes back with the new reason, so fix
the flow first. It also lists files a flow is holding for review (the Require Review step), with the size before and
after; its fix is **approve**, the same as Reviewed in Tdarr, after which the flow carries on. Both fixes are checked
against Tdarr afterwards. A line at the top of the page says whether the Tdarr check is off, what it last found, or why
Tdarr couldn't be read.

With `VGC_PROWLARR_URL` and `VGC_PROWLARR_API_KEY` set, the doctor lists each indexer Prowlarr has switched off
after failures, with the time it comes back. A finding goes once Prowlarr stops reporting the indexer, and an indexer
you disabled yourself isn't listed. This only reads from Prowlarr. A line at the top of the page says whether the
Prowlarr check is off, what it last found, or why Prowlarr couldn't be read.

### Download cleanup

With qBittorrent or SABnzbd set up, the doctor lists downloads in three sections:

- **download leftover:** Radarr or Sonarr grabbed it, and what it was for has left the library. A season pack is
  listed only once every episode from it has.
- **likely download leftover:** in a Radarr or Sonarr category with no record of the grab, and a name that matches
  nothing in either. This covers removals from before cleanup was set up. Check these before approving.
- **manual download:** anything else, including unfinished torrents (approving one removes it at once) and whatever is
  in SABnzbd's completed folder with no history entry, once it's a day old.

Nothing is removed until you approve it, and nothing at all unless `VGC_DELETE_LIVE=true`. An approved torrent goes,
files included, once it reaches the share limit set in qBittorrent; dismiss it to cancel. Set qBittorrent's action at
the limit to **stop**, not remove, or it drops the torrent itself and leaves the files. Files another torrent also uses
are kept. For an NZB the app deletes the files from the completed folder itself, then removes the history entry.

Radarr and Sonarr forget what they grabbed when a movie or series is removed, so the app copies it on every doctor run.

### Stuck downloads

A download Radarr or Sonarr won't import is listed under **doctor → downloads**, and posted to the admin channel.

- **Import anyway** imports it as Radarr or Sonarr identified it, over their objection (can't tell whether it's a sample,
  matched by ID, not an upgrade and so on). It's offered when every file is identified and no two as the same thing.
- **Pick what each file is** matches the files to a movie or episodes yourself, for an unexpected episode, unverified
  scene numbering, a full season or a file that couldn't be parsed.
- Nothing is imported while a download is unpacking, locked, short of free space or failed.
- A finished download with **no video in it, no audio, or a dangerous or executable file** is removed, blocklisted and
  searched for again, without asking. Disc images count as video. The files are looked at through Radarr and Sonarr, and
  if they can't be seen nothing is removed. Until `VGC_DELETE_LIVE=true` it only says what it would remove. An archive
  your downloader doesn't unpack counts as no video.

### Disc images

The converter turns the titles on a disc image (`.iso`, `.img`) or an unpacked disc (a `VIDEO_TS` or `BDMV` folder)
into movie or episode files. It needs the converter, a second container
(`ghcr.io/voidgrid/voidgrid-cleaner-converter`, HandBrake with Intel Quick Sync); see [the compose
examples](#compose). The doctor lists discs in your libraries, and offers each disc in a stuck download on that
download's fix page. Follow a **convert** link and either choose the show and say which title is which episode, or say
it is a movie and pick the movie (the longest title is preselected). Episodes are encoded to 10-bit HEVC at quality 24
and movies to 8-bit at 23, up to 1080p, with AAC stereo and `eng,spa,jpn` audio and subtitles, all changeable per
disc. Each file is written into the movie or season folder, with `comment=<VGC_CONVERTER_TAG>` so a transcoder can
leave it alone, and Radarr or Sonarr rescans to take it in. A file that comes out shorter or longer than its title is
rejected. Anything that already has a file is only replaced if you tick replace: the old file is deleted once the new
one is in place. The converter never changes the disc image, but if that image is the movie's file in Radarr, ticking
replace deletes it once the new file is in place. **Doctor → discs** shows progress. HDR isn't tone-mapped, and
copy-protected discs can't be read.

The converter's settings, all but the last required:

| Variable | Meaning |
| --- | --- |
| `VGC_CONVERTER_TAG` | Text put in each new file's `comment` tag |
| `VGC_CONVERTER_INPUT` | Folders to look for disc images in, comma-separated |
| `VGC_CONVERTER_OUTPUT` | The movie and TV library folders, comma-separated; files are written straight into them |
| `VGC_CONVERTER_LISTEN` | Address it listens on; default `0.0.0.0:8791` |

**The converter has no sign-in.** Put it on a private network that only voidgrid-cleaner joins, and publish no port:
anything that can reach it can list your disc images and have them converted.

A disc stuck in the download queue has a **convert** link on its doctor fix page, one per disc. Once every disc in
that download has been imported, and nothing picked from it is waiting or failed, the download is removed, without a
blocklist or a search (with `VGC_DELETE_LIVE=true`; this deletes the disc, and ends seeding for a torrent).

The converter writes each file straight into the movie's or season's folder, under a temporary name until it has been
checked, and Radarr or Sonarr then rescans. It never overwrites a file and never changes a disc.

- Mount the movie and TV libraries in the converter **read-write, at the same paths Radarr and Sonarr see them**, and
  list them in `VGC_CONVERTER_OUTPUT`.
- Mount download folders read-only.
- Its user (`1000:1000` in the examples) must be able to write the libraries.
- Give it `/dev/dri` and the render device's group.

Conversions run one at a time. The converter keeps its queue in memory: if it restarts, unfinished ones show as failed
and you send them again.

### Downloads

Anything in Radarr's or Sonarr's download queue isn't listed as missing, and neither is a show with no files while
something of it is in the queue.

The **downloads** page shows Radarr's and Sonarr's queues together, with each item's real reason when it's stuck. A stuck
download appears on the doctor page with its fixes, and is posted once: straight away if Radarr or Sonarr
won't import it or it
failed, since those never clear on their own, and after 15 minutes if it's only a warning, such as a stalled
download. The fixes: import it as Radarr or Sonarr identified it, remove it,
blocklist only, or blocklist and search. With `VGC_DISCORD_ADMIN_CHANNEL` set, it's also posted there with buttons for remove
and both blocklists; only an admin whose Discord account is linked on the users page can press them.

The users page also suggests links from the Discord ID each user has in their Seerr notification settings. Nothing
is linked until an admin confirms it.

### Log

The **log** page shows who decided what: status changes, deletions and each of their steps, Keep and Add me presses, and
settings changes. At the **audit** log level, the default, it also records every call the app makes to another service while
acting: method, path and result, never keys or tokens. **Normal** leaves those out. Entries older than the
**log expiry** on the
settings page (default 90 days) are removed.

### Watch history

A watch counts if either Plex or Tautulli has it. Plex's history goes back further; Tautulli adds partial plays. If Tautulli
is down, plays keep arriving from Plex, and a deletion only needs one of the two to confirm nobody is watching. Plays of
items since removed from Plex can't be tied to anything in the library.

Plex reattaches old history when something is added again. Here a re-add starts clean: plays from before an
item's added date
don't count. Plex's own watched marks aren't changed.

### Daily digest

Once a day, at the time on the **settings** page (default 05:30), the bot posts what's going in the next day, the one
thing anyone can still act on. It goes to `VGC_DISCORD_ADMIN_CHANNEL`, or the main channel if that isn't set. It names
shows, never episodes, tags nobody and has no buttons. What was deleted and which ephemeral shows are waiting on
someone are on the **status** page instead. With `VGC_DISCORD_ADMIN_CHANNEL` set, a second post in that channel covers
failed or held deletions, sync errors, new doctor findings, unlinked users and disk levels. Days with nothing to say
post nothing.

### Ephemeral shows

Each episode of an ephemeral show is deleted once everyone on the show has
watched it, after the usual notice and delay. The show and later episodes stay.
Its requesters are always on it, and setting a show ephemeral posts it to
Discord with an **Add me** button. Anyone can also add themselves on the
**ephemeral** page, which lists these shows for everyone signed in.

Someone whose Discord account isn't linked to a Seerr user is added once an
admin links them on the **users** page; the bot tags the user set on the
**settings** page (default: the server owner) to say so. Discord and the status
screen never list episodes, and Discord never posts them one by one: the daily digest names the show and
how many are going, and Keep on the show's page keeps those episodes while it stays ephemeral. Only shows
Sonarr manages lose episodes, and a show with nobody on it loses none.

### Deletion

Admins press **delete** on an item. A Discord bot posts it to a channel, and
the app deletes it 24 hours after Discord confirms the post; if the post fails,
the clock doesn't start. Until then anyone in the channel can press **Keep**,
and the **status** screen can keep, postpone or cancel it. Right before deleting, the app checks that nobody
is watching and
asks Radarr and Sonarr whether they manage the item. On the **settings** page,
admins can change the window deletions run in, 03:00 to 05:00 by default, or
clear it to delete at any time; anything due outside it waits for the window
to open.

Items Radarr or Sonarr manage are unmonitored and cleared from the queue
before their files go, so they can't be downloaded again, then removed from
Seerr. Anything else is deleted through Plex. If two Plex items match the same
movie or show, neither is deleted: only one of them is Radarr's or Sonarr's
files, so the deletion fails and says so until the match is fixed.

Single episodes can go too: a show's card has an **episodes** link for admins,
listing every episode Plex has with a **delete** button. Each goes through the
same notice and delay, named on its own (Show S01E02), and Sonarr stops
monitoring it so it isn't downloaded again; the show and its other episodes
stay. Keep on the show stops its episodes going.

Until `VGC_DELETE_LIVE=true`, deletions run as a dry run: the status screen
shows what would have happened and nothing is deleted. Items scheduled during a
dry run stay dry-run after you turn it on. Doctor fixes are not part of the dry
run: except for deleting stray files and removing a show folder, a fix you
apply really changes Plex, Radarr, Sonarr, Seerr or the disk.

### Discord bot

Create an application in the Discord Developer Portal, invite its bot to your
server with View Channels and Send Messages, and set the three `VGC_DISCORD_`
variables. Once the app is running, set the application's **Interactions
Endpoint URL** to `https://<host>/discord/interactions`.

That path must be reachable from the internet and must not sit behind anything
that bans on failed requests: Discord sends invalid signatures on purpose to
test it, and every request is checked against the application's public key.
In the main channel it accepts Keep and Add me, neither of which can start a
deletion. A Keep works straight away; people who press it appear on the
**users** page, where admins can link them to a Seerr user to show who it was.
In the admin channel it also accepts the stuck download buttons (remove,
blocklist only, blocklist and search), and only from a Discord user linked to a
Seerr admin.

### Pages

Library pages start with 32 items and load more as you scroll. Posters are
fetched in the background, so they're usually on disk before anyone needs them. Open pages check
for changes every 5 seconds, so a Keep pressed in Discord shows up by itself.
Everything also works without JavaScript, as plain links and forms.

### Requests

Everyone else works on what they requested, from the item's card: **make ephemeral** applies at once, because
anyone can add
themselves to an ephemeral show, and only from no status, so it never overrides an admin. **ask to keep** and **ask to
delete** wait on the **requests** page, where admins approve or deny them. Approving one settles the item: any
other ask on it is
denied. Conflicting asks are marked. Space-based is for admins only. Admins can let a user skip approval; their asks then
apply at once, unless someone else's ask on the same item is waiting.

The **settings** page also shows each disk holding a library with its range and the download folders on it, and the
space-based items in the order they'd go. Admins choose who skips approval under **settings**, **users**.

Admins' menu groups the rest: **library** holds labels and collections; **doctor** holds downloads, sync and the log;
**settings** holds libraries and users.

### Who can sign in

Anyone with a Seerr account, using Plex or a Seerr local account. Seerr users
with **Admin**, **Manage Requests** or any **Auto-Approve** permission are admins here; everyone else manages
only what they requested. Someone removed from Seerr is signed out at the next sync.

### Backups

Back up the `/data` directory (one SQLite file plus its `-wal`/`-shm` files
while running).

## License

MIT, see [LICENSE](LICENSE).
