# Changelog

## [0.2.1](https://github.com/johnbuluba/rreading-glasses-proxy/compare/v0.2.0...v0.2.1) (2026-12-18)


### Bug Fixes

* **deps:** update module go.yaml.in/yaml/v3 to v4 ([#18](https://github.com/johnbuluba/rreading-glasses-proxy/issues/18)) ([5a6360d](https://github.com/johnbuluba/rreading-glasses-proxy/commit/5a6360d8f291e5bb4df3cddf31bc1ddd3634d937))

## [0.2.0](https://github.com/johnbuluba/rreading-glasses-proxy/compare/v0.1.2...v0.2.0) (2026-12-08)


### Features

* **proxy:** answer author refreshes only from local instances by default ([#21](https://github.com/johnbuluba/rreading-glasses-proxy/issues/21)) ([2bcfd3e](https://github.com/johnbuluba/rreading-glasses-proxy/commit/2bcfd3e925e4ceac1112a68f809b01d25c0cf2cc))


### Bug Fixes

* **proxy:** refuse public answers for a different author, work or series ID ([#19](https://github.com/johnbuluba/rreading-glasses-proxy/issues/19)) ([5315d8c](https://github.com/johnbuluba/rreading-glasses-proxy/commit/5315d8ca62855927e8abc18d514dae57ecc85297))

## [0.1.2](https://github.com/johnbuluba/rreading-glasses-proxy/compare/v0.1.1...v0.1.2) (2026-12-07)


### Bug Fixes

* **cache:** reject entries too large for the encoding format ([#12](https://github.com/johnbuluba/rreading-glasses-proxy/issues/12)) ([c4d0152](https://github.com/johnbuluba/rreading-glasses-proxy/commit/c4d01524c2a526a3158b6504e6691f4d07cce0b5))

## [0.1.1](https://github.com/johnbuluba/rreading-glasses-proxy/compare/v0.1.0...v0.1.1) (2026-12-07)


### Bug Fixes

* **deps:** update module go.yaml.in/yaml/v3 to v3.0.6 ([#3](https://github.com/johnbuluba/rreading-glasses-proxy/issues/3)) ([8eb9037](https://github.com/johnbuluba/rreading-glasses-proxy/commit/8eb90370279669054ac7410bec054fcea9250a5e))
* **image:** run as numeric user 65532 so runAsNonRoot works without runAsUser ([020b70c](https://github.com/johnbuluba/rreading-glasses-proxy/commit/020b70cb955171470d912be4d23e78ec08886844))

## 0.1.0 (2026-12-07)


### Features

* add admin server and main entrypoint ([2f3508c](https://github.com/johnbuluba/rreading-glasses-proxy/commit/2f3508c1f4ab38c03eabf4005d96a60c7ec2f047))
* **cache:** add memory, sqlite and redis stores ([b409115](https://github.com/johnbuluba/rreading-glasses-proxy/commit/b40911557d276bdb8ec8e2360c8f01f5df34ac7a))
* **chart:** add helm chart ([cc8a106](https://github.com/johnbuluba/rreading-glasses-proxy/commit/cc8a106934f9c7f94422e28ada735acb37d57a2a))
* **chart:** add project logo as chart icon ([a7e026c](https://github.com/johnbuluba/rreading-glasses-proxy/commit/a7e026cc2f0ff3ad1bd84d10c14a077f01f554a0))
* **config:** load config from file and environment ([c909d2e](https://github.com/johnbuluba/rreading-glasses-proxy/commit/c909d2ec5a94a1b9cda381fd38fc10c15dcafa9f))
* **config:** reject unknown config file keys, warn on unknown env vars ([9e279ea](https://github.com/johnbuluba/rreading-glasses-proxy/commit/9e279ea8c4faec64ada680fa5c157752da67c268))
* **proxy:** local-first proxy with public fallback and cache ([47ab339](https://github.com/johnbuluba/rreading-glasses-proxy/commit/47ab3391f7c7c1bb608a7469dd24b5f22c78e0cb))


### Bug Fixes

* **chart:** disable service links to avoid RRGP_* env collisions ([675b226](https://github.com/johnbuluba/rreading-glasses-proxy/commit/675b226767c1c89145334008eb6f8ec84c232960))
* **image:** make /data writable for the non-root user ([4df19b6](https://github.com/johnbuluba/rreading-glasses-proxy/commit/4df19b64f1506bf196c93c3efc8c8ec5bf13153a))
* **release:** start at 0.1.0 and update Chart.yaml with the generic updater ([27885ab](https://github.com/johnbuluba/rreading-glasses-proxy/commit/27885ab10298f3a993d783f6a984061bb32c2ac6))
