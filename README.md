# replicator

Tooling for the Elegoo Centauri Carbon 2 (CC2) on the LAN, in **one binary**,
`replicator`:

| Command | Runs on | What it is |
|---|---|---|
| `replicator daemon` | the server | The long-running service (a systemd user unit). It holds the **single** connection to the printer, serves the REST API over HTTP, keeps a tally of the filament used from each Canvas spool, and keeps the printer's lifetime print time and its maintenance reminder. |
| `replicator wait` | anywhere | Blocks until the print reaches a layer or a state, then prints one line. |
| `replicator status` | anywhere | What the daemon and the printer are doing. |
| `replicator printers` | anywhere | The printers the daemon knows and you may read: `list` them, with the IDs that `--printer` wants. |
| `replicator spools` | anywhere | How much of each Canvas spool is used, by the daemon's tally; `replicator spools set` sets one. |
| `replicator lifetime` | anywhere | The printer's lifetime print time, as the daemon keeps it: the figure the screen shows, and the live figure with the print in progress; `replicator lifetime set` records the counter read off the printer's screen. |
| `replicator maintenance` | anywhere | The maintenance reminder: the last service, the printing since and the mark due next, and the latest routine entry of each task; `replicator maintenance done` records a service, `replicator maintenance interval` sets the interval, `replicator maintenance log` keeps the routine log (greasing, belt tension), separate from the services. |
| `replicator timelapse` | anywhere | The printer's timelapses: `list` them, and `get` their videos into a directory of this machine. |
| `replicator artifacts` | anywhere | The files the daemon stores (models, G-code, timelapses, snapshots): `list`, `get`, `upload`, `delete`, `download`, and `link` for a signed link. |
| `replicator storage-usage` | anywhere | How much the stored files take up. |
| `replicator queue` | anywhere | The print queues: `list`, `get`, `enqueue`, `reorder`, `pause`, `cancel`, and `emergency-stop`. None of them starts or resumes a print (see "Print queues"). |
| `replicator version` | anywhere | The build version; with `--all`, the daemon's and the printer's too. |

**The daemon is status-only unless you turn actuation on.** It reads the printer's status, files, Canvas,
history and timelapse videos, and never commands the printer or writes to it.
Every request that would (starting, pausing or stopping a print, uploading or
deleting a file, setting auto-refill, loading filament, building a timelapse
video) is answered `403 Forbidden`, and nothing is sent to the printer. See
"What is denied". With `actuation.enable` set, the print queue, and nothing else,
can move the printer (see "Moving the live printer").

```
 your machine                          the server                the printer
 ┌───────────────────────────┐         ┌───────────────────┐       ┌─────────┐
 │ replicator wait           │  HTTP   │ replicator daemon │ MQTT  │         │
 │ replicator status         ├────────►│   REST API        ├──────►│   CC2   │
 │ replicator spools, ...    │         │   database        │ HTTP  │         │
 └───────────────────────────┘         └───────────────────┘       └─────────┘
```

- **The daemon** is the only thing that ever connects to the printer (it
  accepts only a few clients).
- **The other commands** ask the daemon. The server and your machine may be
  the same host: the daemon's address defaults to loopback on both sides.

The printer protocol is in
[`internal/infra/printer/PROTOCOL.md`](internal/infra/printer/PROTOCOL.md);
how the slicer is run is in the
[elegooslicer README](internal/infra/elegooslicer/README.md).

Other Go programs can import [`pkg/driver/cc2`](pkg/driver/cc2), the driver for
bridging a printer on a user's own network. It is read-only unless its caller
allows control, and sends the access code only to the printer it was paired with.
[`pkg/driver/bambu`](pkg/driver/bambu) is the same for Bambu Lab printers in
LAN-Only Mode, which the daemon can have as its own printer too (see "A Bambu Lab
printer"). [`pkg/driver`](pkg/driver) has what the drivers share.

## Install

You need Go (the version in `go.mod`). The same binary is installed on the
server and on your machine.

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=$(git describe --always)" -o build/replicator .
install -D -m 755 build/replicator ~/.local/bin/replicator
replicator version
```

That binary has no web UI. The one Scope loads is embedded with the `ui` build
tag, and has to be built first (you need Node.js and pnpm):

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build && CGO_ENABLED=0 go build -tags ui -trimpath -ldflags "-s -w -X main.Version=$(git describe --always)" -o build/replicator .
```

Without `web/dist` a build with `-tags ui` fails; with an old one it embeds the
old UI. For Scope, also set `artifact.url` (see "Stored files").

### Coming from cc2

This was `cc2` in another repository. Everything named after it changed:

- the binary and the unit (`replicator`, `replicator.service`);
- the environment variables: `CC2_*` is no longer read, `REPLICATOR_*` is;
- the directories: `$XDG_CONFIG_HOME/replicator` and
  `$XDG_STATE_HOME/replicator`. **The default database is now
  `$XDG_STATE_HOME/replicator/replicator.db`.** The daemon does not look for
  `cc2/cc2.db`: stop the old daemon and move the file (with its `-wal` and
  `-shm`, if there are any), or point `db` at it, before the first start.
  Otherwise the tallies, the lifetime counter and the maintenance record start
  empty. The schema is the same.

The old notification settings (`lifetime.milestone.topic`, `maintenance.topic`
and those of the server they were sent to) and `slicer` are gone and are ignored.
Notifications go to a Sharkfin channel now: see "Notifications".

## Configuration

No printer address is built in: it comes from the config file, the environment or ElegooSlicer's own files.

Sources, lowest to highest precedence:

1. a command-line flag (a default only),
2. the config file `$XDG_CONFIG_HOME/replicator/config.yaml` (`~/.config/replicator/config.yaml`),
3. the secrets file `$XDG_CONFIG_HOME/replicator/secrets.yaml`,
4. the environment.

So the environment beats the files, and both beat a flag.

| Key (YAML path) | Environment | Flag | Default | Meaning |
|---|---|---|---|---|
| `host` | `REPLICATOR_HOST` | `--host` (`daemon`) | the only CC2 in ElegooSlicer's printer list | Daemon. The printer's address: a host name or IP, optionally `host:port` with the port of its MQTT broker (default 1883). Without it, the printer list must hold exactly one Centauri Carbon 2. |
| `http.port` | `REPLICATOR_HTTP_PORT` | none | `80` | Daemon. The port of the printer's HTTP service (timelapse downloads, and the serial number where neither `printer.serial` nor the printer list gives it). |
| `access.code` | `REPLICATOR_ACCESS_CODE` | none | from ElegooSlicer's printer list | Daemon. The printer's access code. A secret. |
| `credentials.sealing_key` | `REPLICATOR_CREDENTIALS_SEALING_KEY` | none | none | Daemon. The key that access codes changed through the API are encrypted with in the database: 32 random bytes, in base64 or as 64 hex digits (see "Changing the access code"). Without it none can be changed. A secret. |
| `printer.list` | `REPLICATOR_PRINTER_LIST` | `--printer-list` (`daemon`) | `~/.config/ElegooSlicer/user/printer_list.json` | Daemon. A printer list of ElegooSlicer, if the server has one: the fallback for the printer's host, access code and serial number. The file is only read. |
| `printer.id` | `REPLICATOR_PRINTER_ID` | none | the ID in the database; for a new one that of `$XDG_STATE_HOME/replicator/printer-id`, else made once | Daemon. The ID clients know the printer by (`prt_...`). The database keeps it from the first start on; the daemon does not start with another one (see "The printer's identity"). `prt_legacy_default` is reserved. |
| `printer.name` | `REPLICATOR_PRINTER_NAME` | none | none | Daemon. The printer's display name. |
| `printer.serial` | `REPLICATOR_PRINTER_SERIAL` | none | from ElegooSlicer's printer list, else asked of the printer over HTTP (`http.port`) | Daemon. The printer's serial number, which its MQTT topics need. Set it where the daemon can reach only the printer's MQTT port (1883): it then connects without an HTTP request. Quote it in YAML. It is not logged or served. |
| `printer.driver` | `REPLICATOR_PRINTER_DRIVER` | none | `elegoo_cc2` | Daemon. The kind of the printer: `elegoo_cc2`, or `bambu_lan` (see "A Bambu Lab printer"). |
| `printer.cert.sha256` | `REPLICATOR_PRINTER_CERT_SHA256` | none | none | Daemon. For `bambu_lan`, which needs it: the SHA-256 of the certificate that the printer was paired with. |
| `status.max.age` | `REPLICATOR_STATUS_MAX_AGE` | none | `60` | Daemon. Seconds after which an observed status is stale. |
| `fake.printers` | `REPLICATOR_FAKE_PRINTERS` | none | none | Daemon. IDs of simulated printers to serve beside the real one, for tests. |
| `operator.token` | `REPLICATOR_OPERATOR_TOKEN` | none | none | Daemon. The token of a caller that may use the whole API (see "The listener and who may use it"). A secret. |
| `status.readers.<name>.token`, `.printers` | `REPLICATOR_STATUS_READERS_<NAME>_TOKEN`, `..._PRINTERS` | none | none | Daemon. A caller that may only read the status of the printers listed. A secret. |
| `artifact.clients.<name>.token`, `.permissions`, `.printers` | `REPLICATOR_ARTIFACT_CLIENTS_<NAME>_TOKEN`, ... | none | none | Daemon. A caller that may only use the stored files: what it may do, and with the files of which printers (see "Stored files"). A secret. |
| `queue.clients.<name>.token`, `.permissions`, `.printers` | `REPLICATOR_QUEUE_CLIENTS_<NAME>_TOKEN`, ... | none | none | Daemon. A caller that may only use the print queues of the printers listed, as far as its permissions go (see "Print queues"). A secret. |
| `auth.clients.<name>.token`, `.permissions`, `.printers` | `REPLICATOR_AUTH_CLIENTS_<NAME>_TOKEN`, ... | none | none | Daemon. A caller with one token for any of the status, the stored files and the print queues of the printers listed, as far as its permissions go (see "One token for several permissions"). A secret. |
| `actuation.enable` | `REPLICATOR_ACTUATION_ENABLE` | none | `false` | Daemon. Lets the print queue move the live printer: upload and start what a person confirmed, pause, resume, cancel and stop (see "Moving the live printer"). Bridged printers need it too (see "Bridged printers"). |
| `auth.oidc.issuer` | `REPLICATOR_AUTH_OIDC_ISSUER` | none | none | Daemon. The OpenID Connect issuer (Scope, Passport) whose signed tokens are accepted: the exact `iss`. It is what lets people sign in (see "People who sign in"). |
| `auth.oidc.jwks_url` | `REPLICATOR_AUTH_OIDC_JWKS_URL` | none | from `<issuer>/.well-known/openid-configuration` | Daemon. Where the issuer's keys are. |
| `auth.oidc.audience` | `REPLICATOR_AUTH_OIDC_AUDIENCE` | none | any | Daemon. The `aud` a token must have. Set it where the issuer makes tokens for other services too. |
| `auth.oidc.grants` | `REPLICATOR_AUTH_OIDC_GRANTS` (JSON) | none | none | Daemon. What the callers of the issuer may do: a list of `subject`, `printers` and `permissions`. |
| `artifact.backend` | `REPLICATOR_ARTIFACT_BACKEND` | none | `s3` with `artifact.s3.bucket`, else `fs` | Daemon. Where the stored files are kept: `fs` (a directory), `s3` (a bucket) or `db` (the daemon's database, see "Stored files in the database"). |
| `artifact.dir` | `REPLICATOR_ARTIFACT_DIR` | none | `$XDG_STATE_HOME/replicator/artifacts` | Daemon. The directory of the stored files. One daemon uses it at a time. Used with the `fs` backend only. |
| `artifact.s3.bucket` | `REPLICATOR_ARTIFACT_S3_BUCKET` | none | none | Daemon. Keeps the stored files in this bucket of an S3-compatible storage (Amazon S3, Cloudflare R2, MinIO) and not in a directory (see "Stored files in a bucket"). |
| `artifact.s3.endpoint` | `REPLICATOR_ARTIFACT_S3_ENDPOINT` | none | none | Daemon. The address of the storage: `https://` or `http://` and a host, without the bucket. Needed with a bucket. |
| `artifact.s3.public_endpoint` | `REPLICATOR_ARTIFACT_S3_PUBLIC_ENDPOINT` | none | `artifact.s3.endpoint` | Daemon. The address of the storage in the download links, where clients reach it at another one than the daemon. |
| `artifact.s3.region` | `REPLICATOR_ARTIFACT_S3_REGION` | none | `us-east-1` | Daemon. The region of the bucket. R2 takes `auto`, too. |
| `artifact.s3.prefix` | `REPLICATOR_ARTIFACT_S3_PREFIX` | none | none | Daemon. What the names of the objects begin with, such as `replicator/fort-1`. Daemons with databases of their own need different ones in the same bucket. |
| `artifact.s3.path_style` | `REPLICATOR_ARTIFACT_S3_PATH_STYLE` | none | `true` | Daemon. Whether the bucket is in the path of an address (`https://s3.example/bucket/`) or, with `false`, in its host name. |
| `artifact.s3.access_key_id`, `artifact.s3.secret_access_key` | `REPLICATOR_ARTIFACT_S3_ACCESS_KEY_ID`, `..._SECRET_ACCESS_KEY` | none | none | Daemon. The keys of the storage. Needed with a bucket. Secrets. |
| `artifact.url` | `REPLICATOR_ARTIFACT_URL` | none | `http://` and the host the link was asked for at | Daemon. The address clients reach the daemon's listener at, for the download links: `http://` or `https://` and a host, without a path. Set it where requests for links come through a gateway or a TLS proxy. Not used with `artifact.s3.bucket`. |
| `artifact.link.ttl` | `REPLICATOR_ARTIFACT_LINK_TTL` | none | `300` | Daemon. Seconds a download link works. |
| `artifact.max.size` | `REPLICATOR_ARTIFACT_MAX_SIZE` | none | `1024`, or `256` with the `db` backend | Daemon. The largest file that is stored, in MiB. `0`: any. |
| `artifact.timelapse.max.age`, `artifact.snapshot.max.age` | `REPLICATOR_ARTIFACT_TIMELAPSE_MAX_AGE`, `..._SNAPSHOT_MAX_AGE` | none | `0` | Daemon. Days a stored timelapse or snapshot is kept. `0`: until it is deleted. |
| `artifact.timelapse.max.size`, `artifact.snapshot.max.size` | `REPLICATOR_ARTIFACT_TIMELAPSE_MAX_SIZE`, `..._SNAPSHOT_MAX_SIZE` | none | `0` | Daemon. MiB that all stored timelapses, or all snapshots, may take up; the oldest are deleted first. `0`: no limit. |
| `token` | `REPLICATOR_TOKEN` | none | none | Client. The token the commands send. A secret. |
| `log.level` | `REPLICATOR_LOG_LEVEL` | `--log-level` | `info` | `debug`, `info`, `warn` or `error` |
| `bind` | `REPLICATOR_BIND` | `--bind` (`daemon`) | `127.0.0.1` | Daemon. The address it listens on; an address of your private network for clients on other machines. |
| `port` | `REPLICATOR_PORT` | `--port` (`daemon`) | `3266` | The port the daemon listens on (and, for a client without `url`, the port it looks for the daemon on loopback). |
| `shutdown.timeout` | `REPLICATOR_SHUTDOWN_TIMEOUT` | `--shutdown-timeout` | `60` | Seconds the daemon gets to shut down |
| `url` | `REPLICATOR_URL` | `--url` (`wait`, `status`, `spools`, `timelapse`, `lifetime`, `maintenance`) | `http://127.0.0.1:<port>` | Client. Where the daemon is, e.g. `http://server.example:3266`. |
| `secrets.file` | `REPLICATOR_SECRETS_FILE` | none | `$XDG_CONFIG_HOME/replicator/secrets.yaml` | Path of the secrets file |
| `db` | `REPLICATOR_DB` | `--db` (`daemon`) | `$XDG_STATE_HOME/replicator/replicator.db` | Daemon. Its database: the path of a SQLite file, or a PostgreSQL DSN (`postgres://...`). A DSN holds a password, so it is a secret: a file that sets one must be mode 600. |
| `spool.capacity.default` | `REPLICATOR_SPOOL_CAPACITY_DEFAULT` | none | `1000` | Daemon. Grams of filament on a full spool. |
| `spool.capacity.<1-4>` | `REPLICATOR_SPOOL_CAPACITY_1` ... `_4` | none | the default | Daemon. The capacity of the spools put in one Canvas slot, where they differ. A capacity set for the spool that is in the slot now (`replicator spools set N --capacity G`) beats both. |
| `jam.fallback.enable` | `REPLICATOR_JAM_FALLBACK_ENABLE` | none | `false` | Daemon. **Ignored**: the daemon never loads filament or resumes a print, and logs a warning where this is `true` (see "The jam fallback"). |
| `jam.fallback.margin` | `REPLICATOR_JAM_FALLBACK_MARGIN` | none | `10` | Daemon. How close to its capacity a spool's tally must be for the jam fallback, in percent of the capacity. Only shown in the report. |
| `lifetime.milestone.step` | `REPLICATOR_LIFETIME_MILESTONE_STEP` | none | `50` | Daemon. Hours between the lifetime milestones: one is recorded each time the lifetime print time passes a multiple of it (see "Lifetime print time"). `0` turns them off. |
| `lifetime.milestone.channel` | `REPLICATOR_LIFETIME_MILESTONE_CHANNEL` | none | `sharkfin.channel` | Daemon. The Sharkfin channel of the lifetime milestones, where they go to another one. |
| `maintenance.channel` | `REPLICATOR_MAINTENANCE_CHANNEL` | none | `sharkfin.channel` | Daemon. The Sharkfin channel of the maintenance reminder, where it goes to another one. |
| `sharkfin.url` | `REPLICATOR_SHARKFIN_URL` | none | none | Daemon. The base URL of the Sharkfin server the notifications go to (see "Notifications"). Goes together with `sharkfin.channel`; without both, none are sent. |
| `sharkfin.channel` | `REPLICATOR_SHARKFIN_CHANNEL` | none | none | Daemon. The name of the channel, with or without the `#` (quote it in YAML with one). |
| `sharkfin.token` | `REPLICATOR_SHARKFIN_TOKEN` | none | none | Daemon. The token sent to Sharkfin. A secret. |
| `sharkfin.ca_cert` | `REPLICATOR_SHARKFIN_CA_CERT`, else `SHARKFIN_CA_CERT` | none | none | Daemon. A PEM file of authorities to trust beside the system's. |
| `sharkfin.client_cert`, `sharkfin.client_key` | `REPLICATOR_SHARKFIN_CLIENT_CERT`, `..._CLIENT_KEY`, else `SHARKFIN_CLIENT_CERT`, `SHARKFIN_CLIENT_KEY` | none | none | Daemon. The PEM files of the client certificate, for a server that asks for one (mTLS). Set both or neither. |
| `sharkfin.scope_url` | `REPLICATOR_SHARKFIN_SCOPE_URL` | none | none | Daemon. The address of the web UI, put as a link at the end of each notification. |
| `cad.pylon.url` | `REPLICATOR_CAD_PYLON_URL` | none | none | Daemon. The base URL of Pylon, which shows the live CAD designs to their viewers (see "Live CAD designs"). Without it there are none. |
| `cad.pylon.source` | `REPLICATOR_CAD_PYLON_SOURCE` | none | `replicator` | Daemon. The endpoint source that Pylon has for the daemon's client certificate. |
| `cad.pylon.project` | `REPLICATOR_CAD_PYLON_PROJECT` | none | none | Daemon. The project that the previews belong to. Needed with `cad.pylon.url`. |
| `cad.sharkfin.url` | `REPLICATOR_CAD_SHARKFIN_URL` | none | `sharkfin.url` | Daemon. The base URL of the Sharkfin server with the channels of the designs. What a person or an agent with a token does is done here, with that token and without the daemon's certificate. |
| `cad.sharkfin.mtls_url` | `REPLICATOR_CAD_SHARKFIN_MTLS_URL` | none | `cad.sharkfin.url` | Daemon. The base URL of Sharkfin's listener for client certificates, where the daemon asks its own questions. Only for a Sharkfin that has one apart. |
| `cad.mtls.bind` | `REPLICATOR_CAD_MTLS_BIND` | none | none | Daemon. The IP address and port, such as `127.0.0.1:3267`, of a listener for agents that sign in with a client certificate. Without it there is none. |
| `cad.mtls.cert`, `cad.mtls.key` | `REPLICATOR_CAD_MTLS_CERT`, `..._KEY` | none | none | Daemon. The PEM files of that listener's own certificate. Needed with `cad.mtls.bind`. Renewed files are picked up. |
| `cad.mtls.ca_cert` | `REPLICATOR_CAD_MTLS_CA_CERT` | none | `cad.ca_cert` | Daemon. The PEM file of the authority of the agents' certificates. |
| `cad.mtls.agent_suffix` | `REPLICATOR_CAD_MTLS_AGENT_SUFFIX` | none | none | Daemon. What follows the agent's name in a DNS name of its certificate: with `agents.example`, `modeler.agents.example` is the agent `mtls:modeler`. It has to be what Sharkfin is set to. Without it the name is the common name, and every certificate of the authority is an agent. |
| `cad.preview.bind` | `REPLICATOR_CAD_PREVIEW_BIND` | none | `127.0.0.1` | Daemon. The IP address that the designs' own listeners are bound to. They have no authentication: only Pylon may reach them. |
| `cad.preview.host` | `REPLICATOR_CAD_PREVIEW_HOST` | none | `cad.preview.bind` | Daemon. The address that Pylon reaches those listeners at. |
| `cad.preview.ports` | `REPLICATOR_CAD_PREVIEW_PORTS` | none | any free port | Daemon. Their ports, such as `4300-4399`: one for each live design. |
| `cad.bundle` | `REPLICATOR_CAD_BUNDLE` | none | downloaded to `$XDG_STATE_HOME/replicator/cad` | Daemon. The path of the SolidCraft web editor's release archive. Its checksum has to be that of the version the daemon is built for. With PostgreSQL and the stored files in a bucket or in the database it is not downloaded, and without this key there is no editor (see "A daemon that writes nothing to its host"). |
| `cad.ca_cert`, `cad.client_cert`, `cad.client_key` | `REPLICATOR_CAD_CA_CERT`, `..._CLIENT_CERT`, `..._CLIENT_KEY` | `--ca-cert`, `--client-cert`, `--client-key` (`cad`) | those of `sharkfin.*` | PEM files: an authority to trust beside the system's, and a client certificate. For the daemon, the one that Pylon and Sharkfin know it by; for `replicator cad`, the agent's own, for an `https` daemon that asks for one. |
| `jam.fallback.exceptions` | `REPLICATOR_JAM_FALLBACK_EXCEPTIONS` | none | `1263` | Daemon. The exception codes the jam fallback is about; only shown in the report (a YAML list, or comma-separated in the environment). 1263 is "Toolhead extrusion failed". |

On the server:

```yaml
# ~/.config/replicator/config.yaml
host: printer.example          # or printer.example:1883
bind: 192.0.2.10               # only for clients on other machines; see "The listener and who may use it"
lifetime:                      # optional; these are the defaults
  milestone:
    step: 50                   # hours; 0: no milestones
log:
  level: info
```

On a client machine that is not the server (nothing else is needed there):

```yaml
# ~/.config/replicator/config.yaml
url: http://server.example:3266
```

### Secrets

The access code goes in the secrets file, which only its owner may read:

```sh
install -d -m 700 ~/.config/replicator
install -m 600 /dev/null ~/.config/replicator/secrets.yaml
$EDITOR ~/.config/replicator/secrets.yaml
```

```yaml
# ~/.config/replicator/secrets.yaml (mode 600)
access:
  code: <access code>
```

A secrets file that its group or others can access makes every command stop
with an error naming the file; so does a `config.yaml` that holds a secret
and is not mode 600. The secrets are never logged and no endpoint returns
them. A client machine needs no secrets, except its `token` where the daemon asks for one. Where the daemon runs on a
host whose ElegooSlicer already knows the printer, the access code is read
from the slicer's printer list and no secrets file is needed either.

### A Bambu Lab printer

With `printer.driver: bambu_lan` the daemon's own printer is a Bambu Lab printer in
LAN-Only Mode. It is reached on the local network only, never through the vendor's
cloud.

```yaml
# ~/.config/replicator/config.yaml
host: printer.example
printer:
  driver: bambu_lan
  serial: "<the serial number>"
  cert:
    sha256: "<the SHA-256 of its certificate>"
```

The access code goes into `access.code`, or is set as in "Changing the access code".
ElegooSlicer's printer list is not used.

**Pairing.** Everybody on the network can make a certificate with the printer's
serial number in it, so the daemon goes by the certificate itself. Read its SHA-256
once, on a network you trust:

```sh
openssl s_client -connect printer.example:8883 </dev/null 2>/dev/null |
  openssl x509 -outform DER | sha256sum
```

Nothing with another certificate gets the access code or a file, wherever it is: the
link is down with the reason `serial_mismatch`. The daemon never accepts a new
certificate by itself. If you reset or replaced the printer, read the SHA-256 again
and change `printer.cert.sha256`.

| Port | What for |
|---|---|
| TCP 8883 | MQTT over TLS: the status and the commands |
| TCP 990, and the ports the printer picks for the data | FTP over TLS: the files |
| UDP 2021, to the daemon | the printer's announcements. Optional: where the printer is found if its address changed |

**Control.** The printer accepts commands only while its Developer Mode is on. A
status has a `control_availability` of its own, beside the link:

| `control_availability` | Meaning |
|---|---|
| `AVAILABLE` | control is allowed, and the printer accepts it |
| `WATCH_ONLY` | control is not allowed: `actuation.enable` is off, or the owner of a bridged printer set it so |
| `DEVELOPER_MODE_OFF` | control is allowed, and the printer says that its Developer Mode is off |
| `UNAVAILABLE` | control is allowed, and the printer does not say whether it accepts it |
| unspecified | not known, as while the link is down |

Only with `AVAILABLE` is anything written to the printer. With the others it is
watched, and its link stays up.

What differs from the Centauri Carbon 2:

- The printer starts only sliced 3MF files. Plain G-code is put into one, unchanged.
- It has no emergency stop on the network: one sends the same stop as a cancel, ahead
  of everything that waits. Use the printer's own switch in an emergency.
- `bed_level_force` and `auto_refill` are refused. The plate that is chosen is for the
  person who confirms the start; the printer is not told of it.
- There is no spool tally, lifetime, maintenance reminder or notification for it, and
  its files, history and timelapses are not served.

It has been tested against a fake printer only, not against a real one.

### Changing the access code

A person who is signed in (see "People who sign in") and has the permission
`printer:configure` for the printer can change its access code while the daemon
runs, with `POST /v1/printers/{printer_id}/credentials`. It needs a sealing key:

```sh
openssl rand -base64 32   # 32 random bytes; 64 hex digits work too
```

```yaml
# ~/.config/replicator/secrets.yaml (mode 600)
credentials:
  sealing_key: "<the key>"
```

- **Stored encrypted**: AES-256-GCM, bound to the printer, in the table
  `printer_credentials`. The key is never in the database, so back it up apart
  from it. A key that is no 32 bytes stops the start.
- **It wins over the configured one**: a saved access code is used in place of
  `access.code` and the printer list. One that cannot be decrypted (another key,
  no key, a damaged row) is never passed over for them: the link stays down with
  the reason `credential_unreadable` until the access code is entered again or
  the right key is back.
- **Tried first**: the daemon tries the new code on the printer before it saves
  it, and then makes its connection anew with it, without a restart. `force` saves
  it without that, but only where the printer does not answer.
- **Sent to no other device**: a Bambu Lab printer has to show the certificate that
  it was paired with. Of a Centauri Carbon 2, before every use of an entered or saved
  code the daemon asks the configured address over UDP (port 52700), without the code, for
  its serial number. Another one than `printer.serial`, the printer list's or that
  of the printer connected before gets nothing (`serial_mismatch`), and neither
  does a device that does not answer (`endpoint_unverified`). So this needs UDP
  port 52700 and the HTTP port (`http.port`) of the printer beside its MQTT port.
  The configured `access.code` does not. After a change of the printer itself, set
  `printer.serial`.
- Where no serial number is known, the first printer that takes the code settles
  it. A code saved with `force` before that is not used: enter it again when the
  printer is on.

## Running the daemon

```sh
replicator daemon
```

It connects to the printer at once and keeps the connection for as long as it
runs. A failed dial or a lost connection is logged and retried after 5 s,
doubling up to 2 min (back to 5 s once a connection held for a minute); which
printer, and its access code, are worked out again before every dial, so a
printer added or a code changed in the slicer is picked up. It never exits on
its own. SIGTERM or SIGINT shuts it down in order: requests in flight finish
and the printer connection is closed.

Logs are JSON lines on stdout (the journal, under systemd), with a request ID
on every request line.

### As a systemd user service

The unit is [`systemd/replicator.service`](systemd/replicator.service): it runs
`~/.local/bin/replicator daemon` with `Restart=always`, `RestartSec=10`, and is
wanted by `default.target`. It takes its configuration from the files above;
there is no environment file.

```sh
install -D -m 644 systemd/replicator.service ~/.config/systemd/user/replicator.service
systemctl --user daemon-reload
systemctl --user enable --now replicator.service
replicator status
journalctl --user -u replicator
```

A user service stops when the user's last session ends unless lingering is on
for that user (`loginctl enable-linger`, once).

Run one daemon per printer. Its printer client ID is fixed (`1_PC_` + 10
digits hashed from the server's host name), so every reconnect and restart
reuses the firmware's registration. Clients are not limited: any number of
waits and status calls share the daemon's one connection.

### The listener and who may use it

Without tokens configured, the daemon has **no authentication**: whoever can
reach its listener can read the printer's status, files and timelapses, and
change the daemon's own records (the tallies, the lifetime counter, the
maintenance log) and its stored files. Nobody can control the printer through it, with or without a
token.

With `operator.token`, any `status.readers`, `artifact.clients`,
`queue.clients` or `auth.clients`, or `auth.oidc.issuer` set, every request needs `Authorization: Bearer <token>`, except `GET /v1/health`,
`GET /ui/health` and the download links, which are signed:

```yaml
# secrets.yaml of the daemon (mode 600)
operator:
  token: <at least 32 characters>
status:
  readers:
    dashboard:
      token: <at least 32 characters>
      printers: [prt_example]
```

The operator may use the whole API. A status reader gets `GET /v1/printers` and
`GET /v1/printers/{printer_id}/status` for its printers, and nothing else; a
printer it was not given is answered like one that does not exist. An artifact
client gets the stored files only (see "Stored files"), and a queue client the
print queues only (see "Print queues").

#### One token for several permissions

The entries above are separate callers, and no two of them may have the same
token. A program that needs more than one of the status, the stored files and the
print queues, such as one that uploads a file and then queues it, gets an entry
in `auth.clients`:

```yaml
# secrets.yaml of the daemon (mode 600)
auth:
  clients:
    cad:
      token: <at least 32 characters>
      permissions:
        - status:read
        - replicator:artifacts:create
        - replicator:artifacts:read
        - queue:read
        - queue:enqueue
      printers: [prt_example, unassigned]
```

- `permissions` are any of `status:read` and those under "Stored files" and "Print
  queues", each by its full name: there is no `"*"` here. At least one is needed.
- `printers` lists the printers that all of them are for. `unassigned` stands for
  the files that belong to no printer, and gives no status and no queue. A printer
  that is not listed is answered like one that does not exist (404).
  As for an artifact client, `replicator:artifacts:create` also stores files for no
  printer, which the client can read only with `unassigned`.
- To queue a file, the client has to be able to read it: it needs
  `replicator:artifacts:read` beside `queue:enqueue`.
- **It is a service, never a person.** It cannot confirm that the bed is clear,
  start, resume or reconcile a print, even with `queue:confirm_start`,
  `queue:control` or `queue:reconcile`.
- It gets none of the rest of the API, which stays the operator's, and cannot
  connect a bridged printer.

`status.readers`, `artifact.clients` and `queue.clients` keep working as before.

#### People who sign in

With `auth.oidc.issuer`, the signed tokens (JWTs) of that issuer are accepted
beside the ones above:

```yaml
# config.yaml of the daemon: nothing here is a secret
auth:
  oidc:
    issuer: https://id.example.com
    audience: scope-web
    grants:
      - subject: "*"                  # every person who is signed in
        printers: ["*", unassigned]   # all printers, and the files of none
        permissions: ["*"]
      - subject: agent-7              # an exact "sub"
        printers: [prt_example]
        permissions: [status:read, queue:read, queue:enqueue]
```

- Without a grant a caller may do nothing. Grants that fit the same caller add up.
  The permissions are `status:read`, `printer:bridge` (see "Bridged printers"),
  `printer:configure` (see "Changing the access code"; for people only, and also for
  recording that maintenance was done) and those under "Stored files" and "Print queues"; `"*"` is all of them. None gives the rest of the API, which stays the
  operator's.
- The signature (RS256, ES256 or EdDSA), `iss`, `exp`, `nbf`, `sub` and, where
  configured, `aud` are checked. The keys are fetched when they are first needed,
  and again for a key ID that is not known, at most every 10 seconds.
- **Who is a person**: a caller whose token has neither `type` nor `actor_type`,
  or `user` or `human` there. `id-token` is fine too, but only as the `type`: the
  ID tokens of Pocket ID have it. An agent, a service, an API key, a client's own
  token (client credentials) and a token on behalf of somebody (`act`) are none:
  `"*"` is not for them, and what only a person may do is denied to them, whatever
  they are granted. No header and nothing else in a request changes that.

- By default it listens on loopback (`127.0.0.1:3266`), for clients on the
  same host. Bound to loopback it also refuses requests that were not
  addressed to a loopback name (`Host` header) or that a web page of another
  origin sent (`Origin` header), so a browser cannot be tricked into calling
  it. The one exception is the `GET` of a signed download link, which a page of
  any origin may send (see "Stored files").
- For clients on other machines, set `bind` to an address of a **private
  network on which every host is trusted** (and `url` on the clients). That is
  the trust assumption: there is no TLS, so a token can be read on the way.
  Without tokens the daemon logs a warning when it starts this way. Do
  not bind it to an address that is reachable from the internet or from a
  network with hosts you do not trust; put a reverse proxy with
  authentication and TLS in front of it if you need that.

### REST API

What the daemon knows of the printer, its own records and its stored files. The
writes below change the daemon's database and its stored files only; none of them sends the printer anything
but a read.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/v1/health` | 200 `{"status":"healthy"}` while the printer connection is up, 503 `{"status":"unhealthy"}` otherwise |
| `GET` | `/v1/info` | Version, the printer connection (`connecting`, `up`, `down` and why) and whether the notifier is on |
| `GET` | `/v1/versions` | For troubleshooting: the daemon's build (version, Go version, commit), the printer connection and, while it is up, the printer's model, name and firmware versions. No serial number. |
| `GET` | `/v1/status` | The printer's merged status and the connection state. With `after=<seq>&wait=<seconds, up to 10>` a long poll: held until something changes. With `refresh=true` the daemon fetches the full status from the printer first. |
| `GET` | `/v1/printers` | The printers the caller may read (`page_size` 1 to 200, default 50; `page_token`) |
| `GET` | `/v1/printers/{printer_id}/status` | One printer's status: the link, how fresh the observation is and when it was made, the state, temperatures and progress |
| `POST` | `/v1/printers/{printer_id}/credentials` | Changes the printer's access code: `{"access_code": "...", "force": false}`. Only for a person with `printer:configure` (see "Changing the access code"); anybody else gets the 404 of a printer that does not exist. Answers with `verified` or `forced`, and the link, never with the code. Refusals have a `code`: `auth_failed` (422), `serial_mismatch` (409), `managed_by_bridge` (409), `unreachable` (503), `sealing_key_unconfigured` (503). Nothing is saved then. |
| `GET` | `/v1/printers/{printer_id}/stats` | What one printer has done, and its maintenance and spools (see "Statistics"). `tz=<IANA name>` is the time zone of the days (default UTC) |
| `POST` | `/v1/printers/{printer_id}/maintenance/{task_id}/done` | Records that a maintenance task was done just now: `{"note": "..."}`, at most 500 characters, or no body. Only for a person with `printer:configure`; anybody else gets the 404 of a printer or a task that does not exist. Answers with the task. Nothing is sent to the printer. |
| `GET` | `/v1/bridge` | WebSocket: connects a printer on a user's own network (see "Bridged printers") |
| `GET` | `/ui/health` | The service manifest (`workfort.common.v1.ServiceManifest`); 267: healthy, without a UI |
| `GET` | `/v1/files` | A page of the printer's files (`storage=local\|usb`, `offset`, `limit`) |
| `GET` | `/v1/files/detail` | One file's details and the filaments it uses (`name`, `storage`, `dir`) |
| `GET` | `/v1/canvas` | The spools, the active one and auto-refill |
| `GET` | `/v1/spools` | The daemon's tally of each spool (used, capacity, remaining, what of it is estimated), the print being accounted, and the jam fallback (`jam_fallback`, always off): the spool it would load, the spools it could load (`backups`), the last fallback |
| `PUT` | `/v1/spools/{spool}` | Sets a spool's tally by hand: `{"used_g": 640}`, `{"capacity_g": 750}` (0: back to the configured capacity), `{"reset": true}` (a new spool), or several at once. Nothing is sent to the printer. |
| `GET` | `/v1/lifetime` | The lifetime print time: the total (as the screen shows it), the live figure (`live`, `live_s`: the total plus the print in progress), the baseline and the time it covers, the jobs added since (task ID, file, start, end, duration, status), the milestone step, the next and the last milestone, and every baseline set (`calibrations`, newest first) |
| `PUT` | `/v1/lifetime` | Sets the baseline: `{"baseline_s": 434400, "verified_at": "2025-03-04T20:15:00Z"}` (`verified_at` defaults to now). Reads the printer's history at once (the backfill) and answers with the counter, `backfilled` (jobs new to the daemon) and, if the history could not be read, `backfill_error`. Nothing else is sent to the printer. |
| `GET` | `/v1/maintenance` | The maintenance reminder: the interval (`interval_h`, 0: off, and when it was set), the live lifetime figure, the service in use (`last`: time, lifetime figure, `basis`, note), the printing since (`since_s`), the mark due next (`due_at_h`), how far off it is (`left_s`, 0 or less: due), `due`, the highest mark handled for that service (`last_reminder`), and every service (`services`, newest first) |
| `GET` | `/v1/maintenance/log` | The routine maintenance log, newest first (`task`, `limit`): `entries` with `id`, `at`, `lifetime_s`, `basis`, `task`, `note`. Separate from the services; never affects the reminder. |
| `POST` | `/v1/maintenance/log` | Records a routine entry: `{"task": "grease rods", "at": "...", "lifetime_s": 829800, "note": "..."}`; only `task` is required. Answers with the entry. |
| `DELETE` | `/v1/maintenance/log/{id}` | Deletes a wrong entry and answers with it. |
| `PUT` | `/v1/maintenance/interval` | Sets the interval: `{"interval_h": 100}` (0: off). The earlier settings are kept. Answers with the reminder. |
| `POST` | `/v1/maintenance/services` | Records a service: `{"done_at": "2025-06-01T18:30:00Z", "lifetime_s": 829800, "note": "rods greased"}`, every field optional (`done_at` defaults to now; without `lifetime_s` the figure is the live one for now, or worked out from the prints for a time in the past). Answers with the reminder and the service (`service`). Nothing is sent to the printer. |
| | | The routes of the daemon's records (`/v1/spools`, `/v1/lifetime`, `/v1/maintenance` and below) take `printer_id=<prt_...>`: the printer whose records are meant. Left out it is the daemon's own; the daemon keeps records of no other, so another ID is a 404 (`...:printer_not_found`). The commands send it with `--printer`. |
| `GET` | `/v1/timelapses` | The prints in the printer's history that have a timelapse, newest first: task ID, file, start and end (unix seconds), and what the printer has (`status`: `none`, `frames`, `video`, `failed`) |
| `GET` | `/v1/timelapses/{task_id}/video` | The built video, streamed from the printer through the daemon (the client never gets the access code). Refused unless the printer is idle. |
| `GET` | `/v1/artifacts` | The stored files the caller may read, newest first (`page_size` 1 to 200, default 50; `page_token`) |
| `POST` | `/v1/artifacts` | Stores a file: `multipart/form-data` with `kind`, optionally `printer_id`, and `file` as the last part. 201 with its metadata |
| `GET` | `/v1/artifacts/{artifact_id}` | One stored file's metadata |
| `DELETE` | `/v1/artifacts/{artifact_id}` | Deletes it. 204 |
| `POST` | `/v1/artifacts/{artifact_id}/download-link` | A signed link to download it: `{"disposition": "attachment"}` (the default) or `"inline"` |
| `GET` | `/v1/storage/usage` | How much the stored files take up (`bucket_kind`, `page_size`, `page_token`) |
| `GET` | `/openapi.json`, `/docs` | The API's OpenAPI description (without the video download, which streams, and the printer, statistics, artifact and storage endpoints and the manifest, which are defined in Proto) |

`/v1/printers` and the status are the ProtoJSON of
`workfort.replicator.v1` (`github.com/Work-Fort/Proto`). In a status:

- `freshness` is `FRESH` only while the link is up, for a status received over
  the present connection and no older than `status.max.age`. Otherwise it is
  `STALE`, with the last values and their original `observed_at`, or
  `UNAVAILABLE` where there never was one.
- `state` is `OFFLINE` whenever the link is not up. `IDLE` does **not** mean
  that the bed is clear.
- `link.reason` is one of `timeout`, `unauthorized`, `too_many_clients`,
  `unreachable`, `disconnected`, `config_error`, `serial_mismatch`,
  `endpoint_unverified`, `credential_unreadable`, or left out.
- `management_mode`, also in the list, says who keeps the access code: `DIRECT`
  (the daemon) or `BRIDGED` (the bridge on its owner's machine). A client asks for an
  access code only for `DIRECT`, never where it is missing or not known.

#### Statistics

`GET /v1/printers/{printer_id}/stats` is the ProtoJSON of
`workfort.replicator.v1.PrinterStatsResponse`. **What is not known is left out, and is
never 0.** Each `..._counted_since` says since when its numbers count: nothing of
before is made up.

- `status:read` for the printer is enough for most of it. `top_users` also needs
  `queue:read`, and `credentials_updated_at` a person with `printer:configure` and a
  printer that the daemon connects to itself.
- **Prints and their time**: for the daemon's own printer from its history, together
  with the queue; a print that both know of counts once. The total is the lifetime
  counter where its baseline is set. The history holds the last 50 prints, so after
  more than that which the daemon did not see, the counting begins anew. Of any
  other printer (a bridged one, or a Bambu Lab printer) only the prints of its queue
  are known, since the first one, and it has no spools and no maintenance here.
- **Days**: the last 30, from midnight to midnight in `tz`. One of which only a part is
  known is left out.
- **People**: a print counts for the person who added it to the queue, or who had it
  started where an agent had added it: only people with a token of the OpenID Connect
  issuer, told apart by issuer and subject. The name is the token's `name` or
  `preferred_username`, unless that looks like an address or an ID. Who has none is
  shown as "Former member".
- **Filament**: `filament_total_g` is the estimate of the spool tallies (see "Spool
  tracking"), and counts on when a spool is changed or its tally is set by hand.
  `filament_efficiency` is read from the G-code of the queue's prints (the comments of
  ElegooSlicer, OrcaSlicer and Bambu Studio). A file that says too little, and a print
  that stopped nobody knows where, are left out.
- **Maintenance**: the service of the reminder (`service`), and each task that the
  routine log has.

The video download is 200 with the file (its printer path in
`X-Replicator-Video-Path`), or an error response if it failed before the first
byte; one that fails halfway breaks the connection, so a client never takes a
cut-off video for a whole one.

An error response (RFC 7807) carries the message that was written for a
client in `detail` and the kind of error in `type` (`urn:replicator:error:busy`,
`...:file_not_found`, `...:not_connected`, ...); anything else (a path, an
address, an internal error) is logged by the daemon and answered with
"internal error".

### Stored files

The daemon keeps files of its own: models, G-code, saved timelapses and
snapshots. Storing one says nothing to the printer and starts nothing. The live
camera is no part of this. The bodies are the ProtoJSON of
`workfort.replicator.v1` (`artifact.proto`, which has all the rules) and, for the
storage usage, of `workfort.common.v1`.

```sh
curl --form-string kind=ARTIFACT_KIND_GCODE -F file=@bracket.gcode http://127.0.0.1:3266/v1/artifacts
curl -X POST http://127.0.0.1:3266/v1/artifacts/art_.../download-link
```

- **Kinds**: `ARTIFACT_KIND_MODEL_STL`, `..._MODEL_3MF`, `..._MODEL_STEP`, `..._GCODE`,
  `..._TIMELAPSE`, `..._SNAPSHOT`. The kind decides the directory (`models/`,
  `gcode/`, `timelapses/`, `snapshots/`) and the limits. `content_type` comes from
  the bytes alone, and is `application/octet-stream` where they confirm nothing.
- **Printer**: a file can belong to a printer the database knows. The simulated
  printers (`fake.printers`) are not in it, so they have no files.
- **Links**: no API route answers with a file's bytes. A link does, on the same
  listener, under `/v1/artifact-objects/`. It is for one version of one file, for
  `GET`, works any number of times until `expires_at` and across a restart, and
  needs no token: **the whole link is a secret**. The daemon does not log it.
  Access is checked for each new link; one that is out already works until it
  expires or the file is deleted. `inline` is only for JPEG, PNG and MP4 files.
- **Links in a browser**: a web page of any origin may read the answer to a link
  (`Access-Control-Allow-Origin: *`), also from a daemon on loopback: the link is
  what authorizes it, and cookies and tokens are not looked at. Scope's 3D preview
  reads files this way. Scope is served over HTTPS, and a browser does not let
  such a page read `http://` addresses, so **`artifact.url` has to be an
  `https://` address** that the browser reaches the daemon at, through a TLS
  proxy. Only a daemon on the browser's own machine (`http://127.0.0.1:3266`)
  works without.
- **Limits**: only timelapses and snapshots have them, and none is set by
  default. They are applied on each upload of the kind, at the start and every
  10 minutes. Models and G-code are never deleted by the daemon.
- **Backup**: the directory and the database belong together. `link.key` in it
  signs the links; without it a new one is made, and older links stop working.

#### Stored files in a bucket

With `artifact.s3.bucket` the files are in a bucket of an S3-compatible storage. Nothing
of them is written to the daemon's host: an upload goes on to the bucket in parts of
8 MiB, of which two are in memory at a time.

```yaml
# secrets.yaml of the daemon (mode 600)
artifact:
  s3:
    endpoint: https://s3.example.com
    bucket: fort-files
    prefix: replicator
    access_key_id: <key ID>
    secret_access_key: <secret key>
```

The same holds for these files as for those in a directory, except:

- **Links** are the storage's own signed URLs, which are secrets, too. A download does not
  pass through the daemon, and `artifact.url` is not used. A link works for 7 days at most,
  and no longer once the daemon's access key is revoked.
- **Links in a browser**: the bucket needs a CORS rule that allows `GET` from Scope's
  origin. Without it the 3D preview cannot read the files.
- **Bridges** fetch files from `artifact.s3.public_endpoint`, so users have to reach it.
- **Permissions**: the keys have to allow reading, writing, deleting and listing the
  objects of the bucket. The bucket has to stay private.
- **Unfinished uploads**: an upload is below `staging/` until it is complete. The daemon
  removes what is older than a day there when it starts. What was cut off between two parts
  is not listed there: give the bucket a lifecycle rule that aborts incomplete multipart
  uploads (R2 has one by default).
- Files are not moved from a directory to a bucket, or back. The database keeps the
  records of the files it had, so move the objects (`models/`, `gcode/`, `timelapses/`,
  `snapshots/`, with the same names) before the daemon starts with the other storage.

#### Stored files in the database

With `artifact.backend: db` the files are in the daemon's own database, SQLite or
PostgreSQL. There is nothing else to set up, and one backup has everything.

```yaml
# config.yaml of the daemon
artifact:
  backend: db
```

The same holds for these files as for those in a directory, also for the links, which the
daemon serves itself and signs with a key that is in the database. Except:

- **Size**: a file is stored in pieces of 1 MiB, one of which is in memory at a time, so
  neither database limits how large it can be. By default the daemon takes up to 256 MiB
  here, because each file makes the database and all its backups larger.
  `artifact.max.size` sets another limit, or none. A directory or a bucket suits many
  large files, such as timelapses, better.
- **Space**: the database uses the space of deleted files again, but its files on the disk
  do not get smaller by themselves. `VACUUM` does that on SQLite, and `VACUUM FULL` on
  PostgreSQL.
- **Who can read the database** can read the files and make links to them.
- **Unfinished uploads**: the daemon removes what is older than a day when it starts.
- Files are not moved between a directory, a bucket and the database. The records of the
  files that were stored elsewhere stay, and their links fail. Delete such files before
  the change, and store them again after it.
- A daemon of a version before this one cannot use the files. Migration `013` rolled back
  deletes them.

#### A daemon that writes nothing to its host

With a PostgreSQL DSN in `db` and with `artifact.s3.bucket` or `artifact.backend: db`, the daemon writes no file and
makes no directory, so it runs with a read-only file system. That takes:

- no printer of its own: without `host` and without a printer list, it only has those
  that users bridge. With `actuation.enable`, a file on its way to a printer of its own is
  kept in `$XDG_STATE_HOME/replicator/spool`, or in the temporary directory for a Bambu Lab
  printer.
- `cad.bundle`, for the live CAD designs: the editor is not downloaded. Without it the
  daemon logs an error, and the designs cannot be shown and take no steps.

### Who may use the stored files

A caller that is not the operator gets what its entry says:

```yaml
# secrets.yaml of the daemon (mode 600)
artifact:
  clients:
    web:
      token: <at least 32 characters>
      permissions: [replicator:artifacts:read, replicator:artifacts:create]
      printers: [prt_example, unassigned]
```

| Permission | What it allows |
|---|---|
| `replicator:artifacts:read` | list and read the files, and get links to them |
| `replicator:artifacts:create` | store files: for the printers listed, or for none |
| `replicator:artifacts:delete` | delete files that it may also read |
| `replicator:storage:read_totals` | `fort_totals` of the storage usage: everything that is stored, without names |
| `replicator:storage:read_impact` | `estimated_reclaimable_bytes` of the buckets that it may also delete from |

`printers` lists the printers whose files these are for, and `unassigned` stands
for the files that belong to none. A file the caller may not read is answered like
one that does not exist.

The storage usage has a bucket per printer with files (`printer`) and one for the
files of none (`unassigned`). `pending_gc_bytes` are deleted files whose removal
from the disk failed and is tried again. The size of backups is not known to the
daemon, and is left out.

### Print queues

Each printer has a queue of print jobs, in the contract `workfort.replicator.v1`
(`queue.proto` of the Proto module). A job is one print of one stored G-code
file (see "Stored files") with fixed options.

**By default nothing in the queue starts a print.** Without `actuation.enable`
jobs can be added, reordered and cancelled, but the printer is never ready for
one, so a confirmation is answered 409 `printer_not_ready`, and an emergency stop
503.

| Request | Permission | |
|---|---|---|
| `GET /v1/printers/{printer_id}/jobs`, `GET /v1/jobs/{job_id}` | `queue:read` | needed for every other request but the emergency stop, too |
| `POST /v1/printers/{printer_id}/jobs` | `queue:enqueue` | the caller must be able to read the file |
| `POST /v1/printers/{printer_id}/queue/reorder` | `queue:reorder` | only the jobs that wait |
| `POST /v1/jobs/{job_id}/pause`, `.../cancel` | `queue:control` | |
| `POST /v1/jobs/{job_id}/resume` | `queue:control` | a person only |
| `POST /v1/jobs/{job_id}/confirmation-challenge`, `.../confirm-start` | `queue:confirm_start` | a person only |
| `POST /v1/jobs/{job_id}/reconcile-dispatch` | `queue:reconcile` | a person only |
| `POST /v1/printers/{printer_id}/emergency-stop` | `queue:emergency_stop` | |

The same from a shell, where a slot is `tool=unit:slot`:

```sh
replicator queue enqueue prt_... --printable art_... --bed-type "Textured PEI Plate" --slot 0=0:2
replicator queue list prt_...            # with the version that reorder wants
replicator queue reorder prt_... --expected-version 7 pjob_b... pjob_a...
replicator queue cancel pjob_...
replicator queue emergency-stop prt_...  # asks once; exit 0 only if the stop was sent
```

What only a person may do has no command: `token` is meant for a token of the configuration.

- **A person confirms every start.** They look at the bed and confirm that it is
  clear, for exactly one start: the job, the bytes, the options, the state of the
  queue and the connection to the printer that they were shown. A confirmation
  works once, for two minutes, and ends when any of that changes.
- **A token of the configuration is never a person.** What only a person may do
  is denied (403) to all of them, the operator's too, to agents and services,
  and to everyone where no token is configured. It takes a person who is signed
  in at `auth.oidc.issuer` and has the permission (see "People who sign in").
- **An unknown start stops the queue.** Where it is not known whether a start
  took effect (the answer was lost, the connection dropped, the daemon
  restarted, an emergency stop came in between), the job becomes
  `DISPATCH_UNKNOWN` and nothing else starts until the printer reports that very
  print, or a person says what they found. The daemon never sends a start again.
- **A print that ends without a word stops the queue, too.** Where a job was
  printing or paused and the printer then stands still without naming the print
  (it was cancelled at the printer, or the printer was switched off and on), the
  job becomes `DISPATCH_UNKNOWN` with the reason `printer_idle_without_job_id`. It
  is not taken for a completed one.
- **An emergency stop waits for nothing**, neither an upload nor the database. It
  is sent at once or answered 503, and is not kept for later. Either way it ends
  the confirmations, starts and resumes that are under way.

Every change and every refused request is in the audit log, with who made it. A
confirmation token is only in the answer to the person: the database has its
SHA-256 digest.

```yaml
# secrets.yaml of the daemon (mode 600)
queue:
  clients:
    planner:
      token: <at least 32 characters>
      permissions: [queue:read, queue:enqueue]
      printers: [prt_example]
```

#### Moving the live printer

`actuation.enable: true` gives the queue a driver for the Centauri Carbon 2. The
rules above stay as they are: every start needs a person who is signed in and
confirms that the bed is clear, so `auth.oidc.issuer` has to be set for anything
to print. Back up the database before you turn it on.

- The file is uploaded as `attempt_<uuid>.gcode`, a name of its own for each
  start. That is how the printer's status tells which print it shows, as it
  reports the name. The files stay on the printer until you delete them there.
- A start is sent once, with the options as confirmed. Where the printer has no
  bed mesh it fails; bed leveling is not forced by itself.
- A pause can be resumed from here only if it was asked for here, on the same
  connection, and the printer shows no exception.
- A cancelled print usually ends as `DISPATCH_UNKNOWN`: what the printer reports
  after it is not known to mean that it is ready, so a person looks and reconciles.
- An emergency stop goes ahead of the commands that have not left yet, and those
  are dropped.
- The jam fallback and the routes under "What is denied" stay off.

The start, pause, resume, cancel and stop commands have been tested against the
fake printer only, not against a real one.

#### Bridged printers

A printer on a user's own network can have a queue here without the daemon ever
reaching that network. Scope Desktop runs the printer's driver on the user's
machine and connects out to `GET /v1/bridge`, a WebSocket with the frames of
`workfort.replicator.v1` (`bridge.proto`). There it is from the next status on: in
`/v1/printers`, with its status, and with a queue.

```yaml
# config.yaml of the daemon
actuation:
  enable: true                        # without it, bridged printers are read-only
artifact:
  url: https://replicator.example.com # where the bridges fetch files
auth:
  oidc:
    issuer: https://id.example.com
    grants:
      - subject: usr_example
        printers: ["*", unassigned]
        permissions: [status:read, printer:bridge, queue:read, queue:enqueue, queue:confirm_start]
```

- **Who**: a caller of `auth.oidc.issuer` with `printer:bridge` for that printer ID,
  by `Authorization: Bearer` only. A cookie, the operator's token and the clients of
  the configuration do not count. The token is checked when the bridge connects.
- **Whose**: the first who bridges a printer ID owns it for good, by issuer and
  subject. Anybody else is refused, and so is the ID of a printer that the daemon
  has itself. Owning a printer gives no other permission: to see its status and use
  its queue takes a grant too, and others can have one.
- **What the daemon does not get**: the printer's address, serial number and access
  code. The contract has no field for them. A frame with an unknown field ends the
  connection, as does a name that looks like an address or a serial number.
- **What it can ask for**: to upload the file of one start, to set auto-refill, to
  start, pause, resume, cancel and stop. Nothing else, and only while the owner
  allows control in Scope and the bridge reports that the printer accepts it
  (`control_availability`, see "A Bambu Lab printer"). The printer of a bridge that
  does not report that is watched only.
- **Files** do not go over the WebSocket. The bridge gets a signed link, good for one
  start and for a short time, and checks the size and SHA-256 before it writes
  anything to the printer. It fetches from a storage on a private network only if
  the user trusted that storage in Scope.
- **Connections**: one per printer. A new one of the owner replaces the one before.
  Every new WebSocket, and every new connection between Scope and the printer, ends
  a confirmation that was under way. If one of them drops after a start was sent, the
  job is `DISPATCH_UNKNOWN` until a person has looked.
- A bridge that connects, and whatever it reports, never says that the bed is clear.

The close codes are 1008 (`access_denied`, `bad_frame`), 1009 (a frame of more than
64 KiB), 4409 (`replaced`: do not connect again by yourself), 1001 (the daemon stops)
and 1013 (try again later).

### Live CAD designs

An agent models a part step by step in the [SolidCraft](https://github.com/tangency-labs/solidcraft)
web editor, and everybody who may read the channel watches it live in Chat. With
`cad.pylon.url` and `auth.oidc.issuer` set, the daemon has these routes, and the
same for agents as an MCP server at `POST /v1/cad/mcp` (Streamable HTTP, one tool for
each operation) and as `replicator cad`:

| Route | Who | |
|---|---|---|
| `POST /v1/cad-designs` | an agent that may write in the channel | Starts an empty design: `channel`, `title`. An agent with a certificate leaves out `channel`. |
| `POST /v1/cad-designs/{id}/bind` | the owner, with a certificate | Connects the design to the live design in Chat: `live_design_id`, `channel_id`. |
| `GET /v1/cad-designs/{id}`, `.../document` | the owner, and the people who may read the channel | Its state; the design in the editor's format. |
| `POST /v1/cad-designs/{id}/steps` | the owner | Does one step: `generation`, `step`, `op`, `args`. |
| `POST /v1/cad-designs/{id}/claim` | the owner | Makes the caller the only writer, with a new `generation`. |
| `POST /v1/cad-designs/{id}/takeover` | a person who may write in the channel | Stops the agent, and lets the person edit in their own page. |
| `POST /v1/cad-designs/{id}/save`, `.../release` | the person who took over | Stores the design and a checkpoint; gives it back without what was not saved. |
| `POST /v1/cad-designs/{id}/end` | the owner, or the operator | Ends it for good. |

- The bodies are those of `workfort/replicator/v1/cad.proto` in Work-Fort/Proto, as
  ProtoJSON: `generation` and `step` are strings, and a zero value is left out. An
  unknown field, operation or argument is a `400`. The MCP tools have plain numbers.
- The operations are a closed list, and none takes code: `cursor`, `sketch_on_plane`,
  `sketch_on_selection`, `rectangle`, `circle`, `finish_sketch`, `select_face`,
  `extrude`, `fillet`, `view` and `orbit`.
- The editor runs in the viewers' browsers, so a step needs at least one page that is
  open and visible (`no_viewer`). The design is the daemon's: what a page makes of a
  step is stored only if it follows from that step and leaves the rest as it was. The
  `result` of a step is from a browser, and proves nothing.
- `step` is one more than the last. The same step sent again is done once. A claim or a
  takeover makes every earlier `generation` useless (`stale_writer`).
- A page that is loaded again, or is shown by a renewed preview, gets the stored design,
  with the open sketch and the selection. No step is done again.
- A viewer can turn, pan and zoom the design for themselves. The editor itself takes no
  input before a takeover: the answer has a `page_token`, which Chat hands to the page
  with `postMessage({type: "workfort.cad.takeover", token})`. Nothing that a person
  changes is stored without a save, and nothing is ever committed anywhere.
- Each design has a listener of its own, a Pylon endpoint and a preview target of its
  own. It has none of the routes above. The end closes it, and every connection to it, at
  once; so does the daemon within seconds when Chat says that it ended the design, or that
  its owner may no longer read the channel. While Chat cannot be reached or cannot tell,
  the design goes on, also over a restart of the daemon.
- With `cad.bundle` the editor is only ever read from that file. If it is missing or has
  another checksum, the daemon does not start.

An agent signs in with a token of `auth.oidc.issuer`, or with a client certificate on the
listener of `cad.mtls.bind`. That listener serves these routes, the MCP server and
`GET /v1/health`, and nothing of the printers; a token that is sent there is ignored. The
daemon cannot act in Chat for an agent that it has no token of, so the agent does that
itself, with its own certificate:

1. `POST /v1/cad-designs` without a channel. The answer has a `preview_ref`.
2. `POST /api/v1/live-designs` at Sharkfin, with that `preview_ref` and the kind `cad_live`.
3. `POST /v1/cad-designs/{id}/bind` with the ID of the answer and its `channel_id`. The
   daemon asks Sharkfin whether the live design is live in that channel, has this preview
   and belongs to this agent, and whether the agent may write there. It asks that again
   for each claim and each new step.
4. The steps. If the channel should be told of a revision, the agent sends the `PATCH`.
5. `POST /api/v1/live-designs/{id}/end` at Sharkfin, which also ends the design here within
   seconds. `.../end` here stops the preview at once, and ends nothing in Chat.

A design that is not bound within 10 minutes is removed. An agent that may no longer write
in the channel can change nothing, while the viewers still see the design.

```sh
replicator cad start --title Bracket --url https://replicator.example:3267 --client-cert agent.pem --client-key agent.key
```

What a caller with a token does in the channel is done with that token, so Sharkfin has
to accept the tokens of `auth.oidc.issuer` with their audience. The daemon's certificate
needs the endpoint source `cad.pylon.source` in Pylon, and in Sharkfin the capability
`sharkfin:live_designs:check_access`. It asks Sharkfin two things that an older Sharkfin
does not know: whether the caller may write in the channel (`can_write` of
`GET /api/v1/live-designs/{id}`), without which nobody can claim, take over or save, and
whether the session stands (`POST /api/v1/live-designs/owner-check`), without which a
design that was ended in Chat goes on here. For an agent with a certificate, that check
also has to know `expected_owner_auth_id` and `can_write`; with a Sharkfin without them the
agent can neither bind, claim nor step. The conflicts (`409`) are `design_ended`,
`stale_writer`, `stale_step`, `human_editing`, `no_viewer`, `step_timeout`, `no_editor`,
`step_refused` and `already_bound`.

### What is denied

Every request that is not in the table above and is not a `GET`, `HEAD` or
`OPTIONS` is answered `403` with the type `urn:replicator:error:control_denied`,
whatever the printer is doing, and sends the printer nothing. That covers
`POST /v1/print/start` (and pause, resume, stop), `PUT /v1/canvas/auto-refill`,
`PUT /v1/files/{name}`, `POST /v1/timelapses/{task_id}/generate` (building a
video is a command to the printer) and any control route that does not exist.

It does not rest on the routes alone: the API handlers and the services are
handed the printer as `domain.PrinterReader`, which has no method that commands
the printer or writes to it, and nothing that follows the printer's status acts
on it. No setting turns these routes on: `actuation.enable` is for the print
queue alone, which has a driver of its own.

The code that controls the printer is still in the tree
(`internal/infra/printer`, `PrintService`, `MachineService`, `ReceiveService`,
`JobService`, the jam fallback's worker), and no command uses it. A start is
sent once: where the printer has no bed mesh (`ErrBedMeshMissing`) it fails, and
is not sent again with a forced bed levelling.

## Notifications

The daemon posts to a Sharkfin channel when:

- a print starts, pauses, finishes, is stopped or fails;
- the printer raises an exception or goes into emergency stop;
- the print goes on from another spool, or a spool holds less by its tally than
  the print still needs;
- the lifetime print time passes a milestone;
- maintenance is due.

Set the server and the channel to turn it on. Without both, nothing is sent; with
only one of them the daemon does not start.

```yaml
# ~/.config/replicator/config.yaml
sharkfin:
  url: https://chat.example
  channel: printer
  scope_url: https://scope.example/replicator   # optional: a link in each message
  ca_cert: /path/to/ca.crt                      # optional
  client_cert: /path/to/client.crt              # optional, with client_key
  client_key: /path/to/client.key
lifetime:
  milestone:
    channel: printer-milestones                 # optional
maintenance:
  channel: printer-maintenance                  # optional
```

```yaml
# ~/.config/replicator/secrets.yaml (mode 600)
sharkfin:
  token: <token>
```

- The token may be left out where the client certificate is enough for the server.
  Over plain `http://` it crosses the network unencrypted, and the daemon logs a
  warning.
- The certificates can also come from `SHARKFIN_CA_CERT`, `SHARKFIN_CLIENT_CERT` and
  `SHARKFIN_CLIENT_KEY`, the variables of the `sharkfin` command. The
  `REPLICATOR_SHARKFIN_*` ones win over them, and both over the files. The client
  certificate is read again for each connection, so a renewed one needs no restart.
- A message is text, with at most the link. It also carries a read-only card that
  says the same, for clients that show cards. The card's only button is "Open
  printer", which opens `scope_url`; it is left out where that is not `https://`.
  A message has nothing that acts on the printer, tags nobody, and nothing is read
  back from the chat.
- A delivery that fails is tried again for up to an hour, then dropped. One that
  the server refuses (a wrong token or channel) is dropped at once. Both are
  logged.
- What happened while the printer connection was down is not reported.

`/v1/info` and `replicator status` say whether the notifier is on
(`notifier      yes`). Milestones and maintenance marks are recorded either way,
with `notified: false` where it is off.

## Waiting for a layer (replicator wait)

`replicator wait` blocks until the running print reaches a layer, then prints one
line and exits. Run it as a background shell command so the assistant is told
when it exits (instead of guessing sleep timers):

```sh
replicator wait --layer 4 --timeout 2h
# layer 4 of 50 reached (fit-tubes-black.gcode)
replicator wait --state finished --timeout 12h
# print finished (fit-tubes-black.gcode)
replicator wait --idle --timeout 10m
# printer idle
replicator wait --bed-below 35 --timeout 1h
# bed 34.8 °C (≤ 35)
replicator wait --bed-above 55 --timeout 10m
# bed 55.2 °C (≥ 55)
```

`--bed-below N` / `--bed-above N` wait until the bed's current temperature is
at or below / at or above N °C, and return at once if it already is. Give
only one, and not with `--layer`, `--state` or `--idle`. On `--timeout` it
exits 1 with e.g. `timeout: bed 42.1 °C, waiting for ≤ 35`.

`--idle` waits until the printer is idle (homing and heating done, no print
running, a finished print included) and returns at once if it already is.

It follows the daemon's status (`GET /v1/status`, a long poll) and asks the
daemon for the file list to get the layer total. It never connects to the
printer and sends no command, so any number of waits run side by side on the
daemon's one connection. `--url` (or `url` / `REPLICATOR_URL`) says where the daemon
is; `--host`, if given, makes the wait refuse a daemon whose printer is
another one. Flags may be spelled with one dash (`-layer 4`).

| Exit | Meaning |
|---|---|
| 0 | `current_layer >= N` (or the state, idle or bed target was reached) |
| 1 | The print finished, stopped, paused or hit an exception before the target; the printer is idle with no print; the printer is in emergency stop; the printer connection was down for 2 minutes; `--timeout` passed; or it was interrupted. The line says which. |
| 2 | Bad usage; the daemon is not running; or the daemon has no printer connection (the line on stderr says why, e.g. the access code was rejected). "Too many clients" is waited out until `--timeout`, since the daemon keeps retrying. |

A pause ends the wait, since a paused print needs attention (e.g. filament
runout). `--layer` on a print already past N exits 0 at once.

An exception ends the wait when the printer raises it. One that is merely
still listed does not: the printer keeps listing a code after the print was
resumed from it (seen with 1263), so the codes listed
when the wait begins are its baseline, and only a new code, or a later time
on a listed one, counts.

## Spool tracking and the jam fallback

### The tally

The daemon keeps, for each Canvas slot, how many grams of the spool in it
are used, in its database, across prints and restarts:

```sh
replicator spools
# spool 1       0 of 1000 g used, 1000 g left (none), PLA #FF0000, ready
# spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active
# spool 3       120 of 1000 g used, 880 g left (set), PETG #000000, ready
# print         bracket.gcode, 40 % accounted, about 120 of 200 g still needed
# jam fallback  off
replicator spools set 2 --used 640      # this spool has 640 g used
replicator spools set 2 --capacity 750  # and is a 750 g spool (0: back to the configured capacity)
replicator spools set 2 --reset         # a new spool: start over
replicator spools --json
```

**The tally is an estimate, not a measurement.** The printer reports no
extrusion counter and no per-spool usage. What it does report is the print's
progress in whole percent, and, per file, the filament weight the slicer
computed (`total_filament_used`, grams). The daemon credits *file weight ×
progress made* to the spool that was active while the progress was made. So:

- It is as good as the slicer's weight (usually within a few percent of the
  real one) and as fine as one percent of the print.
- Progress is the printer's own figure, which follows the file, not the
  filament: a step is credited evenly although the layers differ.
- A change of spool is seen with the next status, so the percent in which it
  happens goes to the old spool.
- Purge, the load and unload moves and anything extruded outside a print are
  not counted. A print whose file detail the printer cannot give (deleted
  meanwhile) is not counted either; `replicator spools` says "not accounted".
- A multi-filament print first seen part-way (the daemon was down while it
  began) is counted from there on only: who used the earlier part is not
  known. A single-filament one is counted from 0.
- A cancelled print counts as far as it got; a finished one counts whole.
  After a restart mid-print the count goes on from the progress last saved.

Taken together the figure is good to about 5 % of a spool, which is why
`basis` says where it comes from: `set` (by hand only), `estimated` (in part
from prints) or `none`.

`replicator spools` lists every slot of the Canvas, with a tally or without one,
and what the Canvas says of it (empty, ready or loaded, and its filament).
The printer's status carries the Canvas only when the printer has pushed
it, so the daemon also reads the Canvas itself: with the first status of
every connection (a daemon started or reconnected in the middle of a print
knows the slots and the active spool at once),
and again whenever the printer's state, the print or its progress in percent
has changed and the status still comes without it. Until the Canvas has been
read, a print is not accounted.

A new spool starts over by itself (a capacity set by hand for the old one goes with it): when a slot goes from empty to holding
filament, or the filament in it changes (material, colour, name or brand).
A spool swapped for an identical one without the slot showing empty in
between cannot be told apart: reset it (`replicator spools set N --reset`).

### The jam fallback

At a spool's end the filament has a kink. Usually the Canvas sees the spool run
out and its own auto-refill switches to the next one. Sometimes the kink jams
instead: the printer pauses with exception 1263 ("Toolhead extrusion failed")
and the Canvas still shows the spool as loaded. The jam fallback loaded the
matching spool then and resumed the print.

**It is off, and cannot be turned on**: it controls the printer. The daemon
does not run it, whatever `jam.fallback.enable` says. After such a pause, load
the spool and resume at the printer. What is left is the report: the spools of
the same material and colour that could take over from the active one
(`backup` in `replicator status`, `jam_fallback.backups` in `GET /v1/spools`)
and the last fallback on record.

A fallback that an earlier version of the daemon was stopped in the middle of is
marked as failed in the database at the next start; nothing is sent for it.

## Lifetime print time (replicator lifetime)

The printer's screen shows a lifetime print-time counter. Its LAN protocol
does not expose it, so the daemon keeps one of its own: a **baseline** read
off the screen, with the time the reading covers ("verified at"), plus the
duration of every print that ended after that time. That **total** is the
figure the screen shows: the screen adds a print when it ends. The **live**
figure adds the print in progress, and grows during a print.

```sh
replicator lifetime set 120h40m --at "2025-03-04 20:15"   # the screen showed 120 h 40 min then
replicator lifetime set 120:40                             # the same, read just now
replicator lifetime
# lifetime  134 h 25 min (screen)
# live      135 h 10 min (incl. print in progress)
# baseline  120 h 40 min, verified 2025-03-04 20:15
# since     +2 prints, 13 h 45 min
# milestone next at 150 h, last 100 h
replicator lifetime --json
```

- The counter adds a print when it ends. So the baseline holds every print
  that ended before `--at` and none that ended after. `--at` takes
  `YYYY-MM-DD HH:MM` (seconds optional) in local time, or RFC 3339; the
  default is now. A time in the future is refused.
- **Setting it again replaces the baseline**: that is how a check against the
  screen is recorded. Every reading is kept, newest first, as `calibrations`
  in `--json` and `GET /v1/lifetime`.
- The total is the baseline plus the duration of every job of the history
  (method 1036) that ended after the baseline's time. The duration is the
  entry's end minus its start, as the history gives them.
- The history keeps only the last 50 jobs, so the daemon records each job
  that has ended (task ID, file, start, end, duration, status) in its
  database as it sees it, and sums those. A job that drops off the history
  later still counts. The daemon reads the history when the printer
  connects, 5 s, 30 s and 2 min after a print ends, every 10 min while
  connected, and once when the baseline is set (the backfill: the jobs the
  history still holds are recorded at once). The print that is running is
  never recorded until it has ended.
- **Live**: the total plus the elapsed time of the print in progress
  (`live` and `live_s` in `--json` and `GET /v1/lifetime`). The elapsed
  time is measured as a finished job is counted: from the start time of the
  print's history entry (`begin_time`) to now. The status carries no start
  time, so the daemon reads the history when the printer connects and 5 s,
  30 s and 2 min after a print starts, and takes the start from the entry
  with the print's task ID. Until it has the start, it uses the status's
  elapsed time (`print_duration`, the `elapsed` of `replicator status`); that may
  leave out pauses and the time before printing, so the figure can step up
  once the start is known or the print ends. A pause keeps counting, as
  the finished job's duration includes it. When the print ends, it counts
  at its final elapsed time until its history entry is recorded (or until
  the last read after the end, if no entry comes), so the live figure goes
  on into the total without a jump. Not printing, live equals the total.
  While the printer cannot be seen, the print in progress is left out.
- Milestones: when the live figure passes a multiple of
  `lifetime.milestone.step` (50 h by default; 0 turns them off), the daemon
  records it, while the print runs: it checks the live figure on the status pushes while
  printing (at most once a minute) and after each history read. Each
  milestone is recorded in the database by its hour mark, once.

`replicator status` shows the counter in one line, after the status line:
`lifetime      135 h 10 min live, 134 h 25 min on screen (verified 2025-03-04 20:15, +2 prints)`
(or `lifetime      not set (replicator lifetime set)`); `--json` adds it as
`lifetime`.

**Assumptions, to check against the screen** (a print was running; the fake
printer of the tests plays them as described here):

- That the screen's counter counts failed and cancelled prints too. The
  daemon counts every job of the history that ended, whatever its
  `task_status`. If a check against the screen shows otherwise, the counted
  jobs and their statuses are in `replicator lifetime --json` (`prints`).
- That a job's duration is its end minus its start. The history has no
  separate print time, so a pause is counted, and heating and levelling
  before the first layer as well, if the printer counts them in the entry.
- That a job's history entry has no end time (0) until it has ended. The
  running print is left out by its task ID either way.
- That the running print's history entry is there from its start, with
  its `begin_time`, under the status's `uuid` as its task ID. Without it,
  the live figure uses the status's `print_duration` (see "Live").
- That the printer's clock and the daemon's agree: the live figure is the
  daemon's now minus the printer's `begin_time`.
- More than 50 jobs ending while the daemon cannot see the printer (down, or
  not connected) would lose the oldest of them.

## Maintenance reminder (replicator maintenance)

The printer is serviced (greased, its belts tensioned, and so on) at fixed
marks of its lifetime print time: every multiple of the **interval**. With
an interval of 100 h, the marks are 100 h, 200 h, 300 h, and so on. A
**service** is recorded with the lifetime figure at that moment, and covers
every mark at or below it; the next mark above it is due. A service at
230 h covers 100 h and 200 h, so 300 h is due; a late one at 305 h covers
300 h, so 400 h is due; an early one at 290 h covers only 200 h, so 300 h is
still due. There is no grace margin: a service just before a mark does not
cover it (record one at the mark's figure with `--hours` to cover it).
Before the first service, the next mark above the live figure is due.

Nothing about it is configuration: the interval and the
services are in the daemon's database, set by the user, and every setting
and service is kept.

```sh
replicator maintenance interval 100h                 # every 100 h; 0 or off turns it off
replicator maintenance done --note "rods greased"     # done now, at the live figure
replicator maintenance done --at "2025-06-01 18:30" --hours 230h15m   # done then, at that figure
replicator maintenance done --at "2025-06-01 18:30"   # done then; the figure from the recorded prints
replicator maintenance
# last      2025-06-01 18:30, at 230 h 15 min (given)
# since     38 h 00 min of printing
# next due  at 300 h, in 31 h 45 min (every 100 h)
replicator maintenance --json
```

- **The interval** (`replicator maintenance interval <hours|off>`, `PUT
  /v1/maintenance/interval`): whole
  hours of lifetime print time. Without one, or with 0, the reminder is off:
  services can still be recorded, nothing is due, and `replicator
  status` leaves the line out. Changing it moves the marks: the due mark is
  the next multiple of the new interval above the last service, and if the
  live figure is already past it, it is due at once.
- **A service** (`replicator maintenance done`, `POST /v1/maintenance/services`) is done at `--at` (default now), at the
  lifetime figure `--hours` gives (a duration such as `230h15m`, or
  `230:15`). Without `--hours`, the figure is the live one for a service
  done now, and for one done earlier it is worked out from the lifetime
  counter (`basis` `prints`): from the baseline whose reading is the latest
  at or before `--at`, adding the recorded prints that ended between the
  two; or, for a time before every reading, back from the earliest reading,
  taking off the prints that ended between. A print that ran across `--at`
  counts up to it. It is only as good as the record: a print that left the
  printer's history (the last 50 jobs) before the daemon saw it is not in
  it; give `--hours` then. Both need the lifetime print time to be set
  (`replicator lifetime set`); a service with `--hours` does not.
- **Corrections**: the newest service recorded is the one in use, whenever
  it was done, so a correction is recorded the same way. The earlier ones
  are kept (`services` in `--json`).
- **Due**: when the live lifetime figure reaches the due mark, the service is
  due, and `replicator maintenance` and `replicator status` say so. The daemon
  checks on the status pushes while printing (at most once a minute) and after
  each history read, and records each mark reached with the service in use.
  Recording a service clears it, unless the printing since a back-dated one has
  reached its next mark already.
- Nothing is due while the lifetime print time is not set.

`replicator status` shows it in one line, after the lifetime line, when an interval
is set:
`maintenance   due at 300 h, in 62 h (last 230 h on 2025-06-01)`, or
`maintenance   DUE at 300 h, now 302 h (last 230 h on 2025-06-01)`, or
`maintenance   due at 300 h, in 70 h (no service recorded: replicator maintenance done)`;
A daemon from
before the reminder has no `/v1/maintenance`, and the line is left out.

### Routine maintenance log (replicator maintenance log)

The small jobs between services (greasing the rods, tensioning the belts) go
in a **routine log**, separate from the services: an entry never resets or
affects the service reminder. Each entry is a free-text **task** (no fixed
list; `grease rods` and `tension belts` are the usual ones), when it was done
(default now), the lifetime figure then (found as for a service: `--hours`,
else the live figure for now, else worked out from the recorded prints), and
an optional note. It is kept in the daemon's database until deleted.

```sh
replicator maintenance log add "grease rods" --note lithium            # done now, at the live figure
replicator maintenance log add "tension belts" --at "2025-06-01 18:30" --hours 230h15m
replicator maintenance log                                             # newest first
replicator maintenance log --task "grease rods" --limit 5 --json       # filter by task, limit, JSON
replicator maintenance log delete 3                                    # a wrong entry (id from the list); to correct one, delete and add again
```

- REST: `GET /v1/maintenance/log` (`task`, `limit`; `{"entries": [...]}`),
  `POST /v1/maintenance/log` (`{"task": "grease rods", "at": "...",
  "lifetime_s": 829800, "note": "..."}`, `task` required, the rest optional;
  answers with the entry) and `DELETE /v1/maintenance/log/{id}` (answers with
  the entry deleted; an unknown id is a 422).
- `replicator maintenance` and `replicator status` show the latest entry of each task and
  the printing since it, one line each, whatever the reminder's interval:
  `routine   grease rods: 38 h 00 min since, last 2025-06-01 at 230 h 10 min`
  (in `replicator status`, `routine       ...`). `--json` has them as `routine` in
  the reminder (`GET /v1/maintenance`).
- Tasks are matched ignoring case and surrounding space (`Grease rods` and
  `grease rods` are one task); a task is at most 100 bytes, a note 1000.

## Timelapses (replicator timelapse)

A print started with its timelapse on leaves frames on the printer; the
printer builds the video from them on request. `replicator timelapse` lists
what the printer has, and saves the videos **that are already built** on the
machine it runs on, through the daemon. Building one is a command to the
printer, which the daemon denies: build it in ElegooSlicer (its device page) or
at the printer first.

```sh
replicator timelapse list
# TASK       FILE                        START             END               STATUS  OUTPUT
# t-shelf    shelf-a-silver-solid.gcode  2026-11-24 16:44  2026-11-24 19:02  frames  shelf-a-silver-solid-2026-11-24-1644.mp4
# t-bracket  bracket.gcode               2026-11-23 09:05  2026-11-23 11:30  video   bracket-2026-11-23-0905.mp4
# t-broken   broken.gcode                2026-11-21 07:15  2026-11-21 08:15  failed  broken-2026-11-21-0715.mp4
replicator timelapse list --json
replicator timelapse get --all --out ~/Videos/replicator
# failed   broken-2026-11-21-0715.mp4: the printer failed to build this video before
# saved    /home/me/Videos/replicator/bracket-2026-11-23-0905.mp4 (13.2 MB)
# failed   shelf-a-silver-solid-2026-11-24-1644.mp4: printer control is disabled: this daemon is status-only, and nothing was sent to the printer
replicator timelapse get bracket --out ~/Videos/replicator
replicator timelapse get --all --out ~/Videos/replicator --wait-idle
```

- `list` shows the prints in the history that have a timelapse, newest
  first: the task ID, the file, the start and end in local time, the status
  (`frames`: only the frames, `video`: the video is built, `failed`: building
  it failed, `none`) and the file `get` saves it as.
- `get` takes `--all` or timelapses by task ID, by file name (with or
  without `.gcode`) or by output name, and `--out DIR` (it must exist). It
  works through them one at a time, oldest first. One whose video is built is
  downloaded. One with frames only is denied, and one the printer failed to
  build before is reported; neither stops the others. Progress goes to stderr.
- The file is `<G-code name without .gcode>-<YYYY-MM-DD-HHMM of the start,
  local time>.<extension of the printer's video path>` (mp4 where the path
  has none). A timelapse whose file is in DIR already, with any extension,
  is skipped, so running `get --all` again fetches only the new ones. A
  download is written to a hidden `.<name>.part` and renamed when it is
  complete.
- **Only while the printer is idle**, as in ElegooSlicer. `get` refuses with exit 1 while the printer is not
  idle; `--wait-idle` waits until it is (and again if a print starts between
  two videos). The daemon refuses a download on its own as well,
  and runs one at a time.
- Exit 0: every timelapse saved or skipped. Exit 1: the printer is not idle,
  or a timelapse failed (its line says why). Exit 2: bad usage, or
  no daemon.

The protocol is in
[PROTOCOL.md](internal/infra/printer/PROTOCOL.md). **Not verified on a real
printer**: the fake printer of the tests plays it as Elegoo's web UI
expects it.

## Stored files (replicator artifacts, replicator storage-usage)

The files the daemon keeps (see "Stored files" under "REST API" for the rules
and the permissions). None of these commands says anything to the printer. The
token they send is `token` of the client's configuration.

```sh
replicator artifacts upload bracket.gcode --kind gcode --printer prt_example
replicator artifacts upload /tmp/export.stl --kind stl --name bracket.stl --json
replicator artifacts list --page-size 20
# ID       KIND   SIZE     PRINTER      CREATED           FILE
# art_...  gcode  12.3 MB  prt_example  2026-12-30 10:15  bracket.gcode
replicator artifacts get art_...
replicator artifacts download art_... -o bracket.gcode
replicator artifacts link art_... --disposition inline
replicator artifacts delete art_...
replicator storage-usage --bucket-kind printer
```

- `--kind` is `stl`, `3mf`, `step`, `gcode`, `timelapse` or `snapshot`. Without
  `--printer` the file belongs to no printer.
- `download` gets a link and reads the file directly from the storage, without
  the token, and follows no redirect. With `-o` the file is written beside its
  place under a hidden name and renamed once its size and SHA-256 are right, so a
  bad download leaves an older file as it was. Without `-o` the bytes go to
  stdout before they can be checked: **look at the exit code**.
- `link` is the only command that prints a link. **The whole link is a secret**:
  whoever has it can download the file until it expires.
- `storage-usage` says `unknown` for a count the daemon did not give, which is not
  0, and `withheld` for the totals where the token may not read them.
- `list` and `storage-usage` show one page, and `--page-token` for the next one.
  `--json` prints the ProtoJSON of the contract, in which an unknown count is
  absent.
- Exit 0: done. Exit 1: the daemon refused it, or the download failed. Exit 2:
  bad usage, or no daemon.

## Status and version

```sh
replicator status            # exit 0 connected to the printer, 1 not connected, 2 no daemon
replicator status --json
replicator version           # this binary's version
replicator version --all     # this binary's, the running daemon's and the printer's (--json for JSON); always exit 0
```

`--printer <id>` picks the printer; it is needed only where the caller may read
more than one. `--json` prints the `PrinterStatusResponse` of
`GET /v1/printers/{printer_id}/status` and nothing else: the spools, the lifetime and the
maintenance are in the `--json` of their own commands.

```
printer       prt_example (CC2)
link          up since 2026-01-02T15:00:00Z
status        fresh, observed 2026-01-02T15:04:05Z
state         printing
file          bracket.gcode, layer 2 of 50, 37 %
```

`status` is `fresh`, `stale` or `unavailable` (see "REST API"). With a stale
status, the values below it are the last ones known.

While the printer is printing a file, the text output adds two lines: `elapsed`
(the print duration, and of about what the whole file takes: the print
duration plus the remaining time) and `ends` (the estimated end, in local time,
now plus the remaining time). Both are left out when the printer is not
printing, the status is not fresh or the printer reports no time.

While the printer is connected, the text output also shows the material, in
the words of `replicator spools`, after the temperatures:

```
spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active
print         bracket.gcode, 40 % accounted, about 120 of 200 g still needed
jam fallback  off
backup        spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready
```

- `spool`: the spool the printer prints from (the active one), or
  `spool         none active`.
- `print`: the print's filament need, while the daemon accounts a print.
- `jam fallback`: `off` (see "The jam fallback").
- `backup`: every spool that could take over from the active spool, one line
  each, lowest first, or `backup        none`. Shown whenever a spool is active,
  so the backups are visible long before the spool nears its
  end. They are of the same material and colour, ready, not finished and
  not used up by their tally. The daemon reports them as
  `jam_fallback.backups` in `GET /v1/spools`; a daemon from before that leaves the
  line out.
- `last`: the last jam fallback on record, if any (from an earlier version of
  the daemon).

The lifetime print time is one line after the `status` line, whether the
printer is connected or not (see "Lifetime print time"). A daemon from before
the counter has no `/v1/lifetime`, and the line is left out; another error
shows as `lifetime      could not be read: <why>`. The maintenance reminder follows it, the same way, when an
interval is set (see "Maintenance reminder").

If the daemon's spool report cannot be read (an older daemon without spool
tracking, or an error), the status is still printed, with a line
`spools        could not be read: <why>`.

`replicator version --all` is for troubleshooting:

```
client    1.4.0 (3f2a9c1d7b60)
daemon    1.3.0 (9e81c04a52ff) at http://server.example:3266
printer   Centauri Carbon 2 "CC2", firmware 01.02.03
mismatch  the client is replicator 1.4.0 and the daemon is replicator 1.3.0; they are one binary and should be the same build on both machines
```

A daemon that is not reachable and a printer that is not connected are
reported in their lines, with the reason. A daemon too old to have
`/v1/versions` still shows its version (from `/v1/info`), so the mismatch
shows.

## Coexisting with ElegooSlicer

The printer's MQTT broker takes several clients, and each one registers with
a client ID (`1_PC_` + digits, the slicer's scheme). The daemon is one more
client next to ElegooSlicer (SDK port 1883, web UI 9001, camera 8080), and the
only one this tooling ever makes. It never takes over or kicks another client.

- The printer limits how many clients can register. If it answers "too many
  clients", the daemon keeps retrying with backoff and `replicator status` says
  so until it is in; close another client (a second slicer, pycentauri).
- It sends the slicer's heartbeat (`{"type":"PING"}` every 10 s).
- Where the access code comes from the slicer's printer list (a daemon on a
  host with ElegooSlicer), it is read before every dial, so changing it in
  the slicer needs no restart.
## Layout

The module follows the hexagonal layout of the Go service architecture
guide. Dependencies point inward only: `domain` imports nothing but the
standard library (and `stateless`, for the jam fallback's state machine), `service` imports only `domain`, and each adapter in
`infra` implements or calls the domain's ports without importing another
adapter. `golangci-lint run ./...` enforces this (depguard rules in `.golangci.yml`),
and that the admin commands never import the printer adapter.

```
main.go               the one binary; the version comes in through -ldflags
cmd/
  daemon/             the daemon subcommand: the server's composition root, HTTP server, ordered shutdown
  admin/              the CLI commands: wait, status, version, spools, timelapse, lifetime,
                      maintenance, artifacts, storage-usage, queue, printers, cad
internal/
  cli/                root command, exit codes
  config/             XDG paths, koanf loading (config file, secrets file, environment), secrets
  domain/             core types, port interfaces, error sentinels, the jam fallback's state
                      machine (standard library, and stateless for the machine)
  service/            the logic over ports:
                        client      WaitService, TimelapseFetcher (saves timelapse videos)
                        daemon      Watcher, StatusFeed, LayerCounter, ResolvePrinter,
                                    PrinterRegistry (the printers and their status),
                                    AccessControl (who may read which),
                                    SpoolService (the tallies), JamFallbackService (its
                                    report only), TimelapseService (lists and streams
                                    timelapse videos), LifetimeService (the lifetime
                                    print time and its milestones), MaintenanceService
                                    (the maintenance reminder), NotifyService (the
                                    notifications; only started with a notifier),
                                    ArtifactService (the stored files: who may do what,
                                    links, limits, storage usage), BridgeService (the
                                    printers on users' own networks), CredentialService
                                    (changes the access code), StatsService (what each
                                    printer has done, and its maintenance tasks),
                                    CADService (the live CAD designs)
                        not wired   PrintService (idle check, start), JobService (slice,
                                    upload, start), MachineService, ReceiveService (uploads)
  infra/
    cadpage/          the viewers' side of the live CAD designs: a listener for each, and the host page
                      of the SolidCraft web editor, which is downloaded and never committed
                      (+ browsertest, a browser and a preview proxy for tests)
    mtls/             the TLS configurations with client certificates, whose files are read again when renewed
    pylon/            registers the live CAD designs with Pylon as preview targets
    printer/          the CC2 protocol client, its wire types, and Link, the daemon's one
                      connection (+ printertest, an in-process fake printer)
    bambuprinter/     a Bambu Lab printer as the daemon's own, over pkg/driver/bambu (+ bambutest,
                      an in-process fake printer)
    fakeprinter/      a simulated printer: the fake driver
    elegooslicer/     ElegooSlicer: its printer list, and where the filament of
                      a G-code file goes (daemon); slicing, presets, GUI (not wired)
    sqlite/, postgres/ the store on each database, with its migrations (goose, embedded)
    sealbox/          encrypts the access codes for the database
    db/               picks the store by the DSN
    storetest/        the store's contract, run against both
    artifactfs/       the stored files in a directory
                      (+ linktest, the contract of the links, run against both)
    artifacts3/       the stored files in a bucket of an S3-compatible storage
                      (+ s3test, an in-memory storage for tests)
    artifactdb/       the stored files in the database
    artifactlink/     the signed links of artifactfs and artifactdb, and their answers
    oidcauth/         the signed tokens of an OpenID Connect issuer, and who of them is a person
    sharkfin/         the notifications, as messages in a Sharkfin channel
    localfs/          local files: the directory videos are saved in; the upload spool (not wired)
    httpapi/          the REST API: handlers, middleware, error mapping; and its client
pkg/driver/           what the printer drivers share: outcomes, downloads, telemetry
  cc2/, bambu/        the drivers, which other programs can import
systemd/              replicator.service, the daemon's user unit
tests/e2e/            end-to-end tests of the built binary (a module of its own)
```

| Port (`internal/domain`) | What it is | Implemented by |
|---|---|---|
| `PrinterReader` | everything the daemon may ask of the printer: the reading ports below, and nothing that commands it or writes to it | `printer.Link`, `bambuprinter.Printer` |
| `PrinterStatusPort` | what the registry needs of a printer: its driver and its status stream, read only | `printer.StatusAdapter`, `bambuprinter.Printer`, `fakeprinter.Printer` |
| `StatusReadAuthorizer` | which printers a caller may read | `service.AccessControl` |
| `StatsStore` | since when what is counted, the prints of the queue, and where their filament went | `sqlite.Store`, `postgres.Store` |
| `FilamentProfiler` | reads from G-code where its filament goes | `elegooslicer.FilamentProfiler` |
| `StatusReader`, `CanvasReader` | the full printer status; the spools | `printer.Link` |
| `StatusFollower` | the live printer status | `printer.Link`; `httpapi.Follower` (through the daemon) |
| `PrinterInfoReader`, `Camera` | attributes, disk, history; snapshot | `printer.Link` |
| `Timelapser` (`HistoryReader`, `TimelapseGenerator`, `FileDownloader`) | the history (also read by the lifetime counter), building a timelapse video, downloading a printer file | `printer.Link` (in the daemon without building a video: that is denied) |
| `FileLister`, `FileDetailReader`, `FileReader` | print files on the printer | `printer.Link`; `httpapi.Client` (list) |
| `FileUploader`, `FileWriter`, `FileDeleter` | upload and delete print files | `printer.Link`; not wired |
| `PrintStarter`, `AutoRefillSetter` | the start command; auto-refill | `printer.Link`; not wired |
| `PrintController`, `MachineController`, `FilamentController` | print, machine and Canvas commands | `printer.Link`; not wired |
| `PrinterConnector`, `HealthChecker` | whether there is a printer connection | `printer.Link` |
| `StatusStream` | one status connection at a time | `printer.Link` |
| `Slicer`, `PresetLister`, `SlicerOpener`, `SlicerProbe` | slice, list presets, open the GUI, is it installed | `elegooslicer.Slicer`; not wired |
| `PrinterDirectory` | look a printer up in the slicer's list | `elegooslicer.PrinterList` |
| `LocalFiles`, `Spooler` | a local file's size; an upload kept on disk on its way | `localfs.Files`, `localfs.Spool`; not wired |
| `SaveDir` | a directory downloads are saved in | `localfs.SaveDir` |
| `QueueStore` | the print queues, the confirmations and their audit log | `sqlite.Store`, `postgres.Store` |
| `ArtifactObjectReader` | the bytes of a stored file, for the printer | `artifactfs.Storage`, `artifacts3.Storage`, `artifactdb.Storage` |
| `QueueDriver` | uploads a file, starts, pauses, resumes, cancels and stops | `printer.QueueDriver` and `bambuprinter.Printer`, with `actuation.enable` only; `fakeprinter.Machine` in tests |
| `ArtifactUploader`, `ConnectionObserver` | a `QueueDriver` whose printer side fetches files itself; one that is told its connection's stored generation | `service.BridgeService`'s printers |
| `CredentialStore`, `PrinterConfigureAuthorizer` | the encrypted access codes; who may change one | `sqlite.Store`, `postgres.Store`; `service.AccessControl` |
| `CredentialSealer`, `CredentialProber` | encrypts an access code; tries one on the printer | `sealbox.Box`; `printer.Prober`, `bambuprinter.Prober` |
| `BridgeStore`, `BridgeAuthorizer` | the bridged printers and whose they are; who may bridge one | `sqlite.Store`, `postgres.Store`; `service.AccessControl` |
| `ArtifactStoragePort` | the bytes of the stored files, and signed links to them | `artifactfs.Storage`, `artifacts3.Storage`, `artifactdb.Storage` |
| `ArtifactBlobStore` | the bytes of the stored files in the database, in chunks, and the key of their links | `sqlite.Store`, `postgres.Store` |
| `ArtifactStore` | the stored files' records | `sqlite.Store`, `postgres.Store` |
| `ArtifactAuthorizer`, `StorageUsageAuthorizer` | what a caller may do with the stored files, and learn of the storage | `service.AccessControl` |
| `Notifier` | deliver one notification | `sharkfin.Notifier` |
| `PrinterIdentityStore` | which printer is the daemon's own; registers it and gives it the records from before printers had IDs | `sqlite.Store`, `postgres.Store` |
| `SpoolStore`, `JamFallbackStore`, `LifetimeStore`, `MaintenanceStore` (with `PrinterIdentityStore` together `Store`), each method for one printer, by its ID | the spool tallies and the print being accounted; the jam fallbacks (table `spool_changes`), their state and transition log (with the actor); the lifetime counter's baselines, recorded jobs and milestones; the maintenance intervals, services, routine log and the marks reached | `sqlite.Store`, `postgres.Store` |

Each consumer takes only the ports it calls. Errors cross the boundary as the
domain's sentinels (`ErrTooManyClients`, `ErrUnauthorized`, `ErrNotConnected`,
`ErrFileNotFound`, `ErrInvalidInput`, `ErrBusy`, `ErrUnavailable`, ...),
checked with `errors.Is`; the adapters map the printer's error codes to
them. What a client is told about an error is its public
message (`domain.PublicMessage`), nothing else. The printer's JSON stays in
the printer adapter (`wire.go`); the domain types carry no wire tags.

The daemon's state (the spool tallies, the jam fallbacks, the lifetime
counter, the maintenance reminder, the records of the stored files, the print queues) is in a database:
SQLite by default, in `$XDG_STATE_HOME/replicator/replicator.db`, or PostgreSQL where `db`
is a `postgres://` DSN. Both run the same embedded migrations on start, and
`GET /v1/health` covers the database as well as the printer connection. There
is no frontend.

### The printer's identity

Every record belongs to a printer (`printer_id`, a foreign key to `printers`),
and `daemon_identity` says which printer is the daemon's own. The daemon settles
that in one transaction after it opened the database and before anything reads or
writes a record:

- The database has its printer: that is the one. A `printer.id` that says
  otherwise is refused (`printer identity conflict`), and the daemon does not start:
  it never gives a printer's records another ID.
- It has none yet: `printer.id`, else the ID in the `printer-id` file an earlier
  version kept, else a new one. The file is read this once and never written. A
  file that holds something else than a printer ID stops the start: correct it, or
  set `printer.id`. Only without a file, or with an empty one, is a new ID made.

Migration `006` gives the records of an older database to the reserved printer
`prt_legacy_default`; the same transaction then gives them to the daemon's printer.
That ID is never served, and cannot be configured. Old entries of the transition
log have no actor: who caused them is not known.

Rolling `006` back works while the database holds the records of one printer, and
is refused otherwise. It drops the printer's ID and the actors, so set `printer.id`
to the same ID before going up again.

## Tests

```sh
golangci-lint run ./... && (cd tests/e2e && golangci-lint run ./...)
go test -race ./...                       # offline: fake printer, mocked slicer, in-process daemon
(cd tests/e2e && go test -race ./...)     # end to end: the built binary against a fake printer
pnpm --dir web test && pnpm --dir web typecheck && pnpm --dir web build
go test -race -tags ui ./...              # with the web UI, after its build
```

The store's contract (`internal/infra/storetest`) runs against SQLite always
and against PostgreSQL where `REPLICATOR_TEST_POSTGRES_DSN` names a server and a
role that may create databases (every test makes one of its own and drops it);
without it the PostgreSQL store's tests are skipped, and say so. With the same variable set the end-to-end suite runs
every daemon on a PostgreSQL database of its own instead of a SQLite file
(`freshDB` in `tests/e2e/db_test.go`), so no end-to-end test is tied to one
backend:

```sh
REPLICATOR_TEST_POSTGRES_DSN=postgres://user@db.example/replicator_test go test ./...
cd tests/e2e && REPLICATOR_TEST_POSTGRES_DSN=postgres://user@db.example/replicator_test go test ./...
```

That nothing controls the printer is tested at each level: the routes
(`internal/infra/httpapi`), the daemon in-process with the jam fallback enabled
in its configuration (`cmd/daemon/statusonly_test.go`), and the built binary
(`tests/e2e/statusonly_test.go`). They check every method the fake printer was
sent against the list of the reading ones. What `actuation.enable` allows is in
`cmd/daemon/actuation_test.go`: a print from the confirmation to its end, and the
fence of one that ends without a word. The bridge is tested there with a fake of
Scope Desktop (`cmd/daemon/bridge_test.go`).

That a daemon with PostgreSQL and a bucket writes nothing to its host is tested in
`cmd/daemon/cloud_zero_disk_test.go` (`TestCloudModeZeroHostDisk`), where the home,
state, configuration, temporary and working directories are read-only. Without
`REPLICATOR_TEST_POSTGRES_DSN` its database is in memory.

The end-to-end tests in [`tests/e2e`](tests/e2e) are a module of their own,
so that `go test ./...` stays quick. They build `replicator` with the race detector
into a temporary directory, once per run, and run it as child processes: the
daemon against a fake printer (`internal/infra/printer/printertest`, on a free
loopback port, with a stand-in for its HTTP service), and, as the client side,
the other commands against the daemon. The fake printer plays the end of a
spool jamming (`statusonly_test.go`), which the daemon must leave alone. It
plays the timelapse export (`timelapse_test.go`): its history and the
download. It plays the history the lifetime counter reads (`lifetime_test.go`): jobs that
ended before and after a reading, one that drops off the history, a print
whose end takes the total past a milestone, and a print in progress whose
start the history gives: the live figure while printing and paused, a
milestone it passes mid-print, and no jump at the end. It plays the maintenance reminder against the
same history (`maintenance_test.go`): the interval set and turned off, no
service, a back-dated service worked out from the prints and one with its
figure given, the countdown, the due mark reached mid-print, a service clearing it, and the due mark
following a changed interval. Never a
real printer or server: a command gets none of the caller's environment, and
`HOME` and the XDG directories point into a temporary directory. Each child
runs in its own process group, which the test signals as a whole and checks
for leftovers, with stdout and stderr on files; a data race any command
reports fails the test. Linux-only.

The live CAD designs are also tested in Chrome or Chromium with the real SolidCraft web
editor, behind stand-ins for Pylon and Sharkfin. The first run downloads the editor's
release (126 MB) to `.cache` and checks its checksum. Never commit it: its name and
artwork have a licence of their own.

```sh
CADLIVE_BROWSER=1 go test -p 1 -run CADLive ./internal/infra/cadpage ./cmd/daemon
CADLIVE_BROWSER=1 CADLIVE_VIDEO=/tmp/cad.mp4 go test -run TestCADLiveEditor ./internal/infra/cadpage   # also records it; needs ffmpeg
```

Live tests exist for the read-only printer calls and the slicer
(`REPLICATOR_LIVE=1`, `ELEGOO_SLICER_TEST=1`); they are skipped unless those are
set, and the first open a printer connection of their own, so don't run them
while the printer is short of client slots.
