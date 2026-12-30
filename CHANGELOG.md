# Changelog

## [0.12.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.11.0...v0.12.0) (2026-12-30)


### Features

* install t3aw from an apt repository on Debian and Ubuntu ([#32](https://github.com/u-nik/t3-code-agentic-worker/issues/32)) ([376fdf0](https://github.com/u-nik/t3-code-agentic-worker/commit/376fdf065184cd35c66bb6e39075f3aec5ac28d4))


### Bug Fixes

* get a new GitHub token when the current one expired ([#31](https://github.com/u-nik/t3-code-agentic-worker/issues/31)) ([d567416](https://github.com/u-nik/t3-code-agentic-worker/commit/d567416bebe8e2fccd13ff278d3aa79b240d60d1))

## [0.11.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.10.0...v0.11.0) (2026-12-24)


### Features

* settle T3 threads that are done ([#30](https://github.com/u-nik/t3-code-agentic-worker/issues/30)) ([fcb69aa](https://github.com/u-nik/t3-code-agentic-worker/commit/fcb69aad868b544b4398bc3af10731d10667ef6f))


### Bug Fixes

* drop a dead GitHub connection after seconds, not minutes ([#28](https://github.com/u-nik/t3-code-agentic-worker/issues/28)) ([49aca03](https://github.com/u-nik/t3-code-agentic-worker/commit/49aca0310c99f3b84cdb88492cbfc9c22e54eae4))

## [0.10.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.9.0...v0.10.0) (2026-12-17)


### Features

* comment why t3aw moved a work item to the failed status ([f0c0627](https://github.com/u-nik/t3-code-agentic-worker/commit/f0c0627c6368824c8822718dad26ac339b0813b4))

## [0.9.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.8.0...v0.9.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* work items assigned to other users only are no longer started, and started work items get the worker's user as assignee. Set `assignee: {assign: false, skip_others: false}` for the previous behaviour. A GitHub token without a user (the installation token of a GitHub App) now needs both set to false.

### Features

* assign work items to the worker's user and skip other users' items ([9bee604](https://github.com/u-nik/t3-code-agentic-worker/commit/9bee604f3e3addcfb3a27836050fc0aefe588fac))

## [0.8.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.7.0...v0.8.0) (2026-12-15)


### Features

* cap several workflows together with concurrency groups ([#22](https://github.com/u-nik/t3-code-agentic-worker/issues/22)) ([df6b256](https://github.com/u-nik/t3-code-agentic-worker/commit/df6b2569f3d3655a56d3aa8b31b174e47b46ab06))


### Bug Fixes

* send issues back to ready when a thread hits a usage limit ([#21](https://github.com/u-nik/t3-code-agentic-worker/issues/21)) ([991f1e1](https://github.com/u-nik/t3-code-agentic-worker/commit/991f1e1c22d29d8b54341926a0efa2560d311b3b))

## [0.7.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.6.0...v0.7.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* `dispatcher.type: webhook`, the `dispatcher.webhook` settings, T3AW_WEBHOOK_URL/T3AW_WEBHOOK_SECRET and `t3aw prompt --t3-task` are gone. `type: webhook` and a `webhook` block are now configuration errors; configure `dispatcher.cli` instead. Configurations without `type` now use the cli dispatcher.

### Features

* remove the T3 Code webhook dispatcher ([#19](https://github.com/u-nik/t3-code-agentic-worker/issues/19)) ([9428e93](https://github.com/u-nik/t3-code-agentic-worker/commit/9428e937941770eafe095f6715118f69ffe58856))
* run several workflows per tracker ([#18](https://github.com/u-nik/t3-code-agentic-worker/issues/18)) ([c76766c](https://github.com/u-nik/t3-code-agentic-worker/commit/c76766c8e2cff2d897aa6fbd86cb35047d460a44))

## [0.6.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.5.0...v0.6.0) (2026-12-10)


### Features

* reload the configuration while running ([#15](https://github.com/u-nik/t3-code-agentic-worker/issues/15)) ([2e7a4cc](https://github.com/u-nik/t3-code-agentic-worker/commit/2e7a4ccf814eb56eff16a6e7f2244b9e7eb006b2))
* wait for blocking work items before starting ([6b9bda6](https://github.com/u-nik/t3-code-agentic-worker/commit/6b9bda604a7c83d56c3148d32d7af30536b1e687))

## [0.5.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.4.1...v0.5.0) (2026-12-10)


### Features

* pin work items to the worker that started them ([#13](https://github.com/u-nik/t3-code-agentic-worker/issues/13)) ([e25b9fd](https://github.com/u-nik/t3-code-agentic-worker/commit/e25b9fd4d1547b57bc95a9015209a5c35d3150b1))

## [0.4.1](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.4.0...v0.4.1) (2026-12-09)


### Bug Fixes

* keep the slot while the agent's thread still works on its pull request ([b2c1a5c](https://github.com/u-nik/t3-code-agentic-worker/commit/b2c1a5c2b16e04f04b2860a90b3a21cb36957788))


### Documentation

* add logo, banner and diagrams to the README ([7086f33](https://github.com/u-nik/t3-code-agentic-worker/commit/7086f3364a4a2b3fda9aef5b2e7e1772a2c78a10))
* address review comments on the README and diagrams ([0687c86](https://github.com/u-nik/t3-code-agentic-worker/commit/0687c86cfce7e2b67e5dedff5c78c91b499a9f06))
* give Jira its own webhook URL and require the prompts' roles ([66272a1](https://github.com/u-nik/t3-code-agentic-worker/commit/66272a125516773d6c589c65b9c66bc6d36e3562))

## [0.4.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.3.0...v0.4.0) (2026-12-09)


### Features

* add Jira as a work item tracker via acli ([4c7e67f](https://github.com/u-nik/t3-code-agentic-worker/commit/4c7e67fa50e5166503466c9a184a6a279cd7bad7))

## [0.3.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.2.3...v0.3.0) (2026-12-09)


### Features

* sign and notarize the macOS binaries ([e2965dc](https://github.com/u-nik/t3-code-agentic-worker/commit/e2965dc04718b47381ef6390d2f66a95d968c064))

## [0.2.3](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.2.2...v0.2.3) (2026-12-09)


### Bug Fixes

* continue the issue's T3 thread when it comes back to ready ([ec5fd49](https://github.com/u-nik/t3-code-agentic-worker/commit/ec5fd49fbba21981adecc14faf5e0f30ebdfe46c))

## [0.2.2](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.2.1...v0.2.2) (2026-12-09)


### Bug Fixes

* stop on configuration errors instead of retrying every poll ([1dc7703](https://github.com/u-nik/t3-code-agentic-worker/commit/1dc7703a377c32b3eaa937fceaac5753ceac7b54))

## [0.2.1](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.2.0...v0.2.1) (2026-12-09)


### Bug Fixes

* **brew:** remove the macOS quarantine flag before generating completions ([c691b19](https://github.com/u-nik/t3-code-agentic-worker/commit/c691b192679cc6c6b7dfb667d97e308460dd5d30))

## [0.2.0](https://github.com/u-nik/t3-code-agentic-worker/compare/v0.1.0...v0.2.0) (2026-12-09)


### Features

* publish a Homebrew cask to u-nik/homebrew-tap ([b388608](https://github.com/u-nik/t3-code-agentic-worker/commit/b388608412092f1aa486aef3fe5d863abc2d1d00))

## 0.1.0 (2026-12-09)


### Features

* T3 Code Agentic Worker CLI ([9b69ba3](https://github.com/u-nik/t3-code-agentic-worker/commit/9b69ba39af9df8bc1feee6c4d26393a03a6209b3))


### Bug Fixes

* find the t3 CLI in ~/.t3/bin when it is not on PATH ([6f9cc02](https://github.com/u-nik/t3-code-agentic-worker/commit/6f9cc02298a8ce3c855409697e2d24ee9fe20def))
* normalize line endings of embedded defaults on Windows ([2fbe8dd](https://github.com/u-nik/t3-code-agentic-worker/commit/2fbe8dd9c84e3bea2e4464c176ff1620fdb92014))
