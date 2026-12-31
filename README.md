# mirror

Copies seven apt sources to an R2 bucket served at [mirror.eeloo.org](https://mirror.eeloo.org), every hour.

- The publishers' signed files are served unchanged. Nothing is signed here.
- Each new index becomes a snapshot. A line in `holds` keeps a source on one snapshot.
- Each run writes a page that shows what every source serves.
- The page also shows our own ImageMagick build next to upstream's and Ubuntu's. The mirror only reads it.

## Run

```sh
go run ./cmd/mirror sync -gpgv /usr/bin/gpgv
```

It reads `sources`, `holds` and `state/`, and needs `CLOUDFLARE_ACCOUNT_ID`, `CLOUDFLARE_R2_ACCESS_KEY_ID` and `CLOUDFLARE_R2_SECRET_ACCESS_KEY`. The `sync` workflow runs it every hour.

The state lives on the `state` branch, one `<source>.json` per source. The workflow checks it out into `state/` and commits there when a source changes.

## Holds

One line per source in `holds`: source, snapshot, end date, reason.

```
sury-php 20261228T200405Z 2027-01-15 php8.5-fpm 8.5.2 breaks sessions
```

A push to `holds` runs the sync. Removing the line makes the newest snapshot live. A hold past its end date stays.

## License

MIT. See [LICENSE.md](LICENSE.md).
