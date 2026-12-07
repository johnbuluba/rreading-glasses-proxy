# rreading-glasses-proxy

A small reverse proxy for [rreading-glasses](https://github.com/blampe/rreading-glasses)
metadata servers. It sends every request to your own instance(s) first and, when they fail
or time out (for example because your Hardcover API quota ran out), answers from a public
rreading-glasses instance instead, optionally caching those fallback answers.

Status: design phase. See
[the design](docs/superpowers/specs/2026-12-07-rreading-glasses-proxy-design.md).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
