# mirror

Copies seven apt sources to an R2 bucket served at [mirror.eeloo.org](https://mirror.eeloo.org), every hour.

- The publishers' signed files are served unchanged. Nothing is signed here.
- Each new index becomes a snapshot. A line in `holds` keeps a source on one snapshot.
- Each run writes a page that shows what every source serves.

## License

MIT. See [LICENSE.md](LICENSE.md).
