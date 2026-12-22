# on-context

A tiny sticky-note board over HTTP. It keeps a small JSON array on disk, and clients push or pull named notes. It's built for things like a phone automation pushing state that another service polls.

Uses only the Go standard library.

## Note shape

```jsonc
{
  "noteName": "weather",
  "noteValue": "{\"WeatherCondition\":\"Windy\",\"FeelsLike\":\"15°C\"}",
  "updated": "2027-01-01T12:00:00Z",
  "persistent": false,
  "oneOff": false
}
```

- `noteValue` is an opaque string. The server doesn't parse it.
- `updated` is set by the server, from the system clock (UTC), on every write.
- Before each request, any note with `persistent: false` and `now - updated > ttl` is deleted.
- A note with `oneOff: true` is deleted by the first read that returns it, unless that read opts out (see below). `persistent` and `oneOff` are independent: a one-off, non-persistent note goes away at whichever comes first, its first read or the TTL.

## API

Every `/notes` route needs `Authorization: Bearer <token>` or `X-Api-Key: <token>`.

| Method | Path | `content` | Status |
|---|---|---|---|
| `GET` | `/notes` | array of notes | `200` |
| `GET` | `/notes/{name}` | the note | `200` / `404` |
| `POST` | `/notes` | the note after upsert | `201` created / `200` updated |
| `DELETE` | `/notes/{name}` | the removed note | `200` / `404` |
| `GET` | `/healthz` | — (no body, no auth) | `204` |

Every JSON response uses the same envelope:

```jsonc
{"content": [ ... ]}                          // success
{"content": null, "error": "note not found"}  // failure
```

Upsert body: `{"noteName": "...", "noteValue": "...", "persistent": true, "oneOff": false}`

- `noteValue` is required when creating a note. If you leave it out on an update, the old value is kept.
- `persistent` and `oneOff` are optional. A new note takes the default from `options` in the config (both `false` out of the box). If you leave one out on an update, the old value is kept.

Reading one-off notes: `GET /notes` and `GET /notes/{name}` accept `?consume=true|false`.

- `consume=true`: one-off notes in the response are deleted as they are returned.
- `consume=false`: nothing is deleted.
- Not given: falls back to `options.oneOff.consumeOnRead` (default `true`).
- `HEAD` never consumes.

```sh
curl -X POST localhost:8080/notes -H "X-Api-Key: $TOKEN" \
  -d '{"noteName":"weather","noteValue":"{\"FeelsLike\":\"15°C\"}"}'
```

## Configuration

Settings are applied in this order, each one overriding the one before: defaults, then `config.json`, then the `.env` file, then process environment variables.

| config.json | env | default |
|---|---|---|
| `listen` | `ONCONTEXT_LISTEN` | `:8080` |
| `dataFile` | `ONCONTEXT_DATA` | `notes.json` |
| `token` | `ONCONTEXT_TOKEN` | — (required) |
| `ttl` | `ONCONTEXT_TTL` | `2h` |
| `options.persistent.default` | `ONCONTEXT_PERSISTENT_DEFAULT` | `false` |
| `options.oneOff.default` | `ONCONTEXT_ONEOFF_DEFAULT` | `false` |
| `options.oneOff.consumeOnRead` | `ONCONTEXT_ONEOFF_CONSUME` | `true` |

`options` holds the defaults for the optional note fields. They apply when a create request leaves a field out, and at startup: if the data file has notes saved before a field existed, the missing field is filled with its default and the file is rewritten once.

Use `-config path` or `ONCONTEXT_CONFIG` to point to a config file somewhere else.

## Run

With Docker, from a clone of this repository:

```sh
cp compose.example.yaml compose.yaml
echo "ONCONTEXT_TOKEN=$(openssl rand -hex 32)" > .env   # other settings: .env.example
mkdir -p data                  # as your normal user (uid 1000)
docker compose pull            # prebuilt image, x86-64 only
docker compose up -d
```

To build from source instead, skip the pull and run `docker compose up -d --build`.

The image is published from `main` once the tests pass, so `latest` can include breaking changes. For a fixed version, replace `latest` in `compose.yaml` with a full commit hash from `main`.

The container runs as `1000:100` with working directory `/data`, so a `./data` folder created by your normal user works as-is. If your host user is different, override it in compose with `user: "<uid>:<gid>"`.

Without Docker (needs Go):

```sh
go install github.com/Twinkle661/on-context@latest
ONCONTEXT_TOKEN=<token> on-context      # notes.json goes in the current directory
```

## License

MIT
