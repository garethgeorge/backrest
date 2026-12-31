# Changelog

## [1.16.0](https://github.com/garethgeorge/backrest/compare/v1.15.1...v1.16.0) (2026-12-31)


### Features

* add the instance ID to hook template variables ([#1583](https://github.com/garethgeorge/backrest/issues/1583)) ([e781f21](https://github.com/garethgeorge/backrest/commit/e781f21723eb9c7a54cab0c9089f044593e59047))
* allow saving pending repos with self-retrying initialization and structured init results ([#1584](https://github.com/garethgeorge/backrest/issues/1584)) ([3842db3](https://github.com/garethgeorge/backrest/commit/3842db38157394a6f2f07fd84963b4c345b50919))
* **hooks:** replace adhoc event system with unified scope + edge triggered hooks with consistent behaviors ([d5f3597](https://github.com/garethgeorge/backrest/commit/d5f3597a0c8816d1d5188b67eae1365b028d8419))
* **packaging:** migrate Homebrew to cask and add Nix package & NixOS module ([#1504](https://github.com/garethgeorge/backrest/issues/1504)) ([3b4e992](https://github.com/garethgeorge/backrest/commit/3b4e992f6b2e3f17c0e05eb9a705d826d82ce6b5))
* **webui:** rework hooks UI and add unified grammar-driven input highlighting ([#1608](https://github.com/garethgeorge/backrest/issues/1608)) ([6985704](https://github.com/garethgeorge/backrest/commit/6985704d8726c0efc5249435cd192cd49b2e3cf2))
* **webui:** syntax-highlighted cron picker, BackrestUI service, and staggered schedule defaults ([#1594](https://github.com/garethgeorge/backrest/issues/1594)) ([506d27b](https://github.com/garethgeorge/backrest/commit/506d27bb0e4625bbc04e192a3984c26f3b9aa1a1))


### Bug Fixes

* **api:** allow omitting selector in GetOperations ([#1610](https://github.com/garethgeorge/backrest/issues/1610)) ([c0bcf2f](https://github.com/garethgeorge/backrest/commit/c0bcf2fbfad8f9359ad3864b0ab0b77d1b7f76f0))
* **api:** fix GetLogs streaming, restore tar handling, dashboard DST, and config validation ([00cca89](https://github.com/garethgeorge/backrest/commit/00cca894dffbcec416fe18472aef4c1c206268cd))
* **api:** increment config modno in AddRepo ([#1551](https://github.com/garethgeorge/backrest/issues/1551)) ([12677d9](https://github.com/garethgeorge/backrest/commit/12677d9d70e4d0a3a9604631a8b0acd9aab74ec6))
* **auth:** close /metrics OPTIONS bypass, protect HashPassword, and harden server lifecycle ([f6a17e5](https://github.com/garethgeorge/backrest/commit/f6a17e5bb69bb8d5500c72803cfbe077dfaf723c))
* **config:** allow spaces in instance IDs ([#1563](https://github.com/garethgeorge/backrest/issues/1563)) ([c52a526](https://github.com/garethgeorge/backrest/commit/c52a526d10af585a9d549e4c03eea7a553688fdd))
* **engines:** prevent progress-pipe deadlocks, harden installers, and dedup rustic helpers ([e1aa74a](https://github.com/garethgeorge/backrest/commit/e1aa74aa2d47be92e5597f1dbc21017c2b0e7f71))
* harden snapshot download streaming, headers, and dump locking ([#1590](https://github.com/garethgeorge/backrest/issues/1590)) ([4ce0d3d](https://github.com/garethgeorge/backrest/commit/4ce0d3dd4541f6a5205feedb0b71386d817bf8f3))
* hide console window when checking Restic version on Windows ([#1528](https://github.com/garethgeorge/backrest/issues/1528)) ([8b009fc](https://github.com/garethgeorge/backrest/commit/8b009fc3debebc6873d30228ce83f97a1b546432))
* **hooks:** format total duration in notification summary as human-r… ([#1490](https://github.com/garethgeorge/backrest/issues/1490)) ([9351a88](https://github.com/garethgeorge/backrest/commit/9351a8894a6474ebf25ef91f266c0db92a3d2b7a))
* **hooks:** harden Docker container rollback, self-detection, and notification hooks ([d5447a8](https://github.com/garethgeorge/backrest/commit/d5447a88789c860ed00d34515e81dcdf0ba342f6))
* **i18n:** add Swedish (sv) translation ([#1522](https://github.com/garethgeorge/backrest/issues/1522)) ([b0e3447](https://github.com/garethgeorge/backrest/commit/b0e34477fd0b0827f54e710a79a18a7904a86b77))
* **i18n:** add Ukrainian locale ([#1388](https://github.com/garethgeorge/backrest/issues/1388)) ([3102709](https://github.com/garethgeorge/backrest/commit/31027099bcc5cbaf38eba4a90df40e0ef7d0b23e))
* **install.sh:** do not run a script whose download was cut short ([#1558](https://github.com/garethgeorge/backrest/issues/1558)) ([d1691e4](https://github.com/garethgeorge/backrest/commit/d1691e4dcb88472c0042ebcec03ea574a4cb7b58))
* **installer:** configure automatic restart on failure on Windows ([#1615](https://github.com/garethgeorge/backrest/issues/1615)) ([097b8cd](https://github.com/garethgeorge/backrest/commit/097b8cd0000eb19923de62d13eba8219f1d127a2))
* **installer:** do not block or open a browser in silent mode ([#1555](https://github.com/garethgeorge/backrest/issues/1555)) ([47bd8dc](https://github.com/garethgeorge/backrest/commit/47bd8dccc7c9aa38a21a92eac5a1ab6be5824ae4))
* **installer:** keep Backrest running when switching to battery power on Windows ([#1573](https://github.com/garethgeorge/backrest/issues/1573)) ([a496626](https://github.com/garethgeorge/backrest/commit/a4966265ae8874498eae022b7e7f4089664cc7f1))
* interrupt restic on Windows when an operation is cancelled ([#1572](https://github.com/garethgeorge/backrest/issues/1572)) ([b7d3e71](https://github.com/garethgeorge/backrest/commit/b7d3e71d8a56c17455b3f2af3854d784642958ed))
* make the login session lifetime configurable ([#1566](https://github.com/garethgeorge/backrest/issues/1566)) ([8c70fd4](https://github.com/garethgeorge/backrest/commit/8c70fd492c9dd61794d3a109d41127179a0b2f9d))
* **orchestrator:** do not block startup on unlocking repos ([#1562](https://github.com/garethgeorge/backrest/issues/1562)) ([bc08e20](https://github.com/garethgeorge/backrest/commit/bc08e201bffc8e861944cf227ef8c1cdd5f8295a))
* **orchestrator:** fix GC retention of pending/history ops, scheduling, and error hooks ([aa83695](https://github.com/garethgeorge/backrest/commit/aa83695ee1be5770857767dc0a1e9b27f9eb17a1))
* **orchestrator:** label operation log times with the correct UTC offset ([#1612](https://github.com/garethgeorge/backrest/issues/1612)) ([27f31ee](https://github.com/garethgeorge/backrest/commit/27f31eeff7c192a1ec8001d911de333e9c0ea05c))
* **packaging:** fix Docker SIGTERM handling, CI tag validation, installers, and scripts ([9bca43a](https://github.com/garethgeorge/backrest/commit/9bca43a4175425d63525676ad5e35241b558a7d8))
* pass --skip-if-unchanged when a plan sets skipIfUnchanged ([#1556](https://github.com/garethgeorge/backrest/issues/1556)) ([0b76873](https://github.com/garethgeorge/backrest/commit/0b76873649f311ace245acf75a6c0240460e4ed0))
* refactor orchestrator for more consistent task scheduling, execution and hook behaviors ([#1503](https://github.com/garethgeorge/backrest/issues/1503)) ([795659b](https://github.com/garethgeorge/backrest/commit/795659bb2cf3db7272ef9473954dd52135f34233))
* **restic:** send SIGINT with 5s grace period on cancellation ([#1565](https://github.com/garethgeorge/backrest/issues/1565)) ([4d826fa](https://github.com/garethgeorge/backrest/commit/4d826fa261a3ee53f3aab8ee7583b8b2681c8b22))
* **restic:** use standard large scanner buffer in outputs parsing ([#1564](https://github.com/garethgeorge/backrest/issues/1564)) ([83e8829](https://github.com/garethgeorge/backrest/commit/83e8829ee141c64ac4d9eac528d6907cf6e1f537))
* **rustic:** don't drop unmatched files when an exclude is negated ([#1561](https://github.com/garethgeorge/backrest/issues/1561)) ([40f99f4](https://github.com/garethgeorge/backrest/commit/40f99f4c90d33bfeb549d648cd636da8e90e62a9))
* **secret:** use dollar-parity escaping before { in secret expansion and migration 007 ([6ddc2ee](https://github.com/garethgeorge/backrest/commit/6ddc2ee2bb3b3cf39311374ee7d99ed21e64d13a))
* **storage:** add logstore owner_opid index and apply SQLite pragmas per connection ([#1614](https://github.com/garethgeorge/backrest/issues/1614)) ([e8d80af](https://github.com/garethgeorge/backrest/commit/e8d80af193e7b88ab335b30b4bd5c2e865d5c23a))
* **storage:** prevent oplog cache poisoning, migration flush loss, and logstore races ([9e1a69d](https://github.com/garethgeorge/backrest/commit/9e1a69dc0c26d4ffd7410811139aabe4945c4715))
* **storage:** restrict oplog, logstore, kvstore, and data dir permissions to 0600/0700 ([b731740](https://github.com/garethgeorge/backrest/commit/b731740f1a949638b1f79e3d8eb4a9580ae2a8db))
* **sync:** detect vanished clients with a server-side HTTP/2 ping ([#1552](https://github.com/garethgeorge/backrest/issues/1552)) ([0444186](https://github.com/garethgeorge/backrest/commit/0444186e41225fc874154826e9b1556ea58b3abc))
* track unlock and initialize operations in oplog ([#1577](https://github.com/garethgeorge/backrest/issues/1577)) ([0c7eec9](https://github.com/garethgeorge/backrest/commit/0c7eec9f704ccee1a7ef7ac2591ce85bb91e12f4))
* warn about surrounding whitespace in plan paths and excludes ([#1539](https://github.com/garethgeorge/backrest/issues/1539)) ([08454d3](https://github.com/garethgeorge/backrest/commit/08454d3bed122e95fa8456c27074257441057389))
* **webui:** allow scrolling long paths in Current Files ([#1523](https://github.com/garethgeorge/backrest/issues/1523)) ([755a59d](https://github.com/garethgeorge/backrest/commit/755a59d7c9376271da3ea73d32482927f692b881))
* **webui:** prevent URIAutocomplete stale-value race and split slow modal tests ([#1597](https://github.com/garethgeorge/backrest/issues/1597)) ([cd6b410](https://github.com/garethgeorge/backrest/commit/cd6b4102bf251b90984374889825abbc19b27909))
* **webui:** protect repo forget & password saving, fix SFTP flags, snapshot browser, and modals ([1553eed](https://github.com/garethgeorge/backrest/commit/1553eed358a6039f1338f8e161ad3f4d5b879060))
* **webui:** show pointer cursor over clickable elements ([#1576](https://github.com/garethgeorge/backrest/issues/1576)) ([dd6ed59](https://github.com/garethgeorge/backrest/commit/dd6ed59d1175543a529ccef4707ceb30f2e17989))
* **webui:** simplify dashboard live progress, reuse shared helpers, and fix operations/docker bugs ([21de72e](https://github.com/garethgeorge/backrest/commit/21de72e4610a293b611c9aececc5ad91a760fb11))
* **webui:** stabilize state sync, log streaming, and shared form controls ([64989c9](https://github.com/garethgeorge/backrest/commit/64989c9430a711c133fbe227dee460335184dc31))

## [1.15.1](https://github.com/garethgeorge/backrest/compare/v1.15.0...v1.15.1) (2026-12-11)


### Bug Fixes

* **schedule:** handle zero lastRan with CLOCK_LAST_RUN_TIME and cron ([#1493](https://github.com/garethgeorge/backrest/issues/1493)) ([d3c6171](https://github.com/garethgeorge/backrest/commit/d3c61715f6ad8c5a42bda10e2458b84babe14f41))

## [1.15.0](https://github.com/garethgeorge/backrest/compare/v1.14.1...v1.15.0) (2026-12-09)


### Features

* Add /healthz and /readyz endpoint for liveness and readiness probes  ([#1259](https://github.com/garethgeorge/backrest/issues/1259)) ([bdaf557](https://github.com/garethgeorge/backrest/commit/bdaf557e5f68dc2fb9d77eed9a0c90e165660bbc))
* add experimental rustic backup engine support ([#1462](https://github.com/garethgeorge/backrest/issues/1462)) ([00fd988](https://github.com/garethgeorge/backrest/commit/00fd98865bf02a5f73db271e8445816830081d9f))
* declarative external config mode, proto field metadata, and secret indirection ([#1465](https://github.com/garethgeorge/backrest/issues/1465)) ([143d476](https://github.com/garethgeorge/backrest/commit/143d476198df6b6ec2b35c9b3fd6e51cd898e7e7))
* **docker:** add multi-container Docker backup plans, discovery, stateful lifecycle hooks, and UI ([#1459](https://github.com/garethgeorge/backrest/issues/1459)) ([c8ab1b9](https://github.com/garethgeorge/backrest/commit/c8ab1b9e32d3cafd58e45956a3b79e5e8bf434d5))
* **release:** enable macOS code signing and notarization ([#1475](https://github.com/garethgeorge/backrest/issues/1475)) ([50dd9bd](https://github.com/garethgeorge/backrest/commit/50dd9bd0a20e804e83b84ba148872e61ac165007))
* **release:** support beta prereleases, promotion workflow, and install.sh --version ([#1463](https://github.com/garethgeorge/backrest/issues/1463)) ([4699a49](https://github.com/garethgeorge/backrest/commit/4699a49786e3db5d282fc84f3a87aafb6055f0ed))
* **webui:** polish shell, dashboard, plan/repo views, hooks, stats, and form primitives ([6b18ba0](https://github.com/garethgeorge/backrest/commit/6b18ba05d2116f85088b066fac64c168947a6b31))
* **windows:** open Web UI with left click ([#1431](https://github.com/garethgeorge/backrest/issues/1431)) ([b62ae1a](https://github.com/garethgeorge/backrest/commit/b62ae1ad1d44e46b19c119ac2b7ed9b399c615a3))


### Bug Fixes

* abort tab stream on pagehide and add webkit reload e2e coverage ([8fd8233](https://github.com/garethgeorge/backrest/commit/8fd8233c7813d8ba33026e308e1b97b251c286ff)), closes [#1306](https://github.com/garethgeorge/backrest/issues/1306) [#1402](https://github.com/garethgeorge/backrest/issues/1402) [#1453](https://github.com/garethgeorge/backrest/issues/1453)
* accept 2xx hook responses, enforce HTTP timeout, and clarify Healthchecks docs ([52a6830](https://github.com/garethgeorge/backrest/commit/52a68305aa4a5943ea9dc60c660ceec041fc05d1)), closes [#1439](https://github.com/garethgeorge/backrest/issues/1439)
* add 3-state Auto/Include/Exclude control for container mounts ([#1468](https://github.com/garethgeorge/backrest/issues/1468)) ([25984ee](https://github.com/garethgeorge/backrest/commit/25984ee34a2002cbc350fdcbbc0387a352c88fe8))
* add environment variables to brew service in goreleaser ([#1415](https://github.com/garethgeorge/backrest/issues/1415)) ([4f06acf](https://github.com/garethgeorge/backrest/commit/4f06acff2177d3fdb1c9961a816ca5c09612b251))
* add permissions selector to pairing token generator and clarify multihost docs ([ae4a0b0](https://github.com/garethgeorge/backrest/commit/ae4a0b0850214acea85881f6a92b696becfe33d8)), closes [#1451](https://github.com/garethgeorge/backrest/issues/1451)
* allow editing repository URI safely ([5d14317](https://github.com/garethgeorge/backrest/commit/5d143178c681d9d6f72c0a559d0de169ae833026)), closes [#1030](https://github.com/garethgeorge/backrest/issues/1030)
* allow outside-click close on read-only log modal ([8fd391b](https://github.com/garethgeorge/backrest/commit/8fd391b527c250c710fc75fb56bf3c2e217bc194)), closes [#1387](https://github.com/garethgeorge/backrest/issues/1387)
* allow repos using process env RESTIC_PASSWORD* in repo modal ([245cd62](https://github.com/garethgeorge/backrest/commit/245cd6293de51b283ca0bc44722bfb7d2fbb607e)), closes [#1433](https://github.com/garethgeorge/backrest/issues/1433)
* avoid duplicate interval backups across queue resets and clock jumps ([2809858](https://github.com/garethgeorge/backrest/commit/2809858b56fd01804cd59ae9a575b7b5d9f218f2)), closes [#1386](https://github.com/garethgeorge/backrest/issues/1386)
* avoid resurrecting protected bytes after forgotten snapshot GC ([09faf19](https://github.com/garethgeorge/backrest/commit/09faf19510b84c12d83645a1b1d751c27e74db82)), closes [#1379](https://github.com/garethgeorge/backrest/issues/1379)
* build mac binary with correct minimum macos version ([#1316](https://github.com/garethgeorge/backrest/issues/1316)) ([af429d1](https://github.com/garethgeorge/backrest/commit/af429d125abca48eb439873f95f67df205c50180))
* clarify multihost config edit permission labels and expose plan scopes ([427e47f](https://github.com/garethgeorge/backrest/commit/427e47f16173381503595ca89471852abee6ccc1)), closes [#1455](https://github.com/garethgeorge/backrest/issues/1455)
* deduplicate indexed snapshots across indexing, multihost sync, and ui ([41c91df](https://github.com/garethgeorge/backrest/commit/41c91df137db9ad0eeea947a0d98b587edc68ca8)), closes [#1361](https://github.com/garethgeorge/backrest/issues/1361)
* denormalize windows drive paths in restore targets ([c760538](https://github.com/garethgeorge/backrest/commit/c76053845e12506ce6a0d418784f29840e7f720d)), closes [#1115](https://github.com/garethgeorge/backrest/issues/1115)
* disable remote-origin toggles cleanly and collapse duplicate sftp.args directives ([21a2749](https://github.com/garethgeorge/backrest/commit/21a2749944f8039567937e40f3bca59c5cdf9b00))
* eliminate peer state emitter deadlock and redundant pairing config writes ([58267d0](https://github.com/garethgeorge/backrest/commit/58267d0cab04fcb5ec808c76287b1a37bed05f3b))
* eliminate queue dequeue lock gap and context cancellation leak ([7c83d1f](https://github.com/garethgeorge/backrest/commit/7c83d1f3cb388f2973c5785214fa3d6a33dbfbd5))
* enforce sync dial and handshake timeouts and clarify traefik tls setup ([2158d2f](https://github.com/garethgeorge/backrest/commit/2158d2f13b745af8c0f4520bb432d4fe1ecc6414)), closes [#1290](https://github.com/garethgeorge/backrest/issues/1290) [#1394](https://github.com/garethgeorge/backrest/issues/1394)
* ensure error hooks trigger across all repo and task failure paths ([0e9603c](https://github.com/garethgeorge/backrest/commit/0e9603c66a96168e39158c39982fd32d0fc36167)), closes [#1058](https://github.com/garethgeorge/backrest/issues/1058)
* evict stale remoteOpIDMapper entries and handle missing ops on delete ([bc17ab6](https://github.com/garethgeorge/backrest/commit/bc17ab6a41414f61278c10866414631ce85bc26c)), closes [#1452](https://github.com/garethgeorge/backrest/issues/1452)
* execute powershell hooks via temp script with powershell escaping ([8e05332](https://github.com/garethgeorge/backrest/commit/8e053326d28ab641171d9cdec0053baa7dceb22d)), closes [#400](https://github.com/garethgeorge/backrest/issues/400)
* exit after printing version ([#1294](https://github.com/garethgeorge/backrest/issues/1294)) ([8afbd30](https://github.com/garethgeorge/backrest/commit/8afbd30743936297ddbc875479ec09e15b58becb))
* handle policyKeepAll retention cleanly without panicking ([ada22a4](https://github.com/garethgeorge/backrest/commit/ada22a4ccf971a05caccfab6b5e2545d70a55c25)), closes [#1399](https://github.com/garethgeorge/backrest/issues/1399)
* harden add-repo validation, setup-sftp input checks, and flag sanitization ([6d38f6f](https://github.com/garethgeorge/backrest/commit/6d38f6ff5730b4028484d62af7ef31c3bee6388c))
* harden install.sh for root without sudo, staged upgrades, group, and launchd ([a61358b](https://github.com/garethgeorge/backrest/commit/a61358b8a3f6fdf6f5132d88e6d8ae606fa6bfce)), closes [#1428](https://github.com/garethgeorge/backrest/issues/1428) [#1421](https://github.com/garethgeorge/backrest/issues/1421) [#1218](https://github.com/garethgeorge/backrest/issues/1218) [#586](https://github.com/garethgeorge/backrest/issues/586)
* harden orchestrator cancellation, error hooks, retries, and lifecycle ([1b6de86](https://github.com/garethgeorge/backrest/commit/1b6de86335d706e03acc5e0e9f8202b6d69a33f3))
* harden queue reset generation tracking and deferred backup rescheduling ([238fb93](https://github.com/garethgeorge/backrest/commit/238fb93e1b75abe7f8f489f96f4840e64d91a52f))
* i18n move hardcoded texts to inlang messages ([#1318](https://github.com/garethgeorge/backrest/issues/1318)) ([dfba211](https://github.com/garethgeorge/backrest/commit/dfba211b6430c8eec602d80b8c166e0ce5d266c7))
* ignore kubernetes service-link URLs in BACKREST_PORT ([e697a34](https://github.com/garethgeorge/backrest/commit/e697a34be982cf3b05230006f10975ac943b52d3)), closes [#885](https://github.com/garethgeorge/backrest/issues/885)
* isolate forget loading state per snapshot ([b4b90f3](https://github.com/garethgeorge/backrest/commit/b4b90f3310703ab5bd8cef412998188f6cf86c14)), closes [#1234](https://github.com/garethgeorge/backrest/issues/1234)
* keep sidebar edit buttons accessible and add Edit Plan button in PlanView ([8ae8b7e](https://github.com/garethgeorge/backrest/commit/8ae8b7e5f3e370e1c65b1c4f2cf6cdde07862bee)), closes [#1080](https://github.com/garethgeorge/backrest/issues/1080)
* make cloud env hint non-blocking and generate uniform passwords ([f1d1ae9](https://github.com/garethgeorge/backrest/commit/f1d1ae9dd515e0d808e3ae9f0960dd422757974e)), closes [#687](https://github.com/garethgeorge/backrest/issues/687) [#1371](https://github.com/garethgeorge/backrest/issues/1371)
* map sync stream auth errors and fix syncapi test assertions ([2367a6b](https://github.com/garethgeorge/backrest/commit/2367a6bf9f7db2a5ba823deabf39d7b7de22373c))
* match bracket filenames literally during windows restore ([0a51712](https://github.com/garethgeorge/backrest/commit/0a51712658a9782a684e3aae0fcb21132aae3360)), closes [#802](https://github.com/garethgeorge/backrest/issues/802)
* **metrics:** pre-register task run counters at zero ([#1341](https://github.com/garethgeorge/backrest/issues/1341)) ([801c07f](https://github.com/garethgeorge/backrest/commit/801c07f45e91031631665e90627fb0c6d0cc5516))
* parse CSV restic options and export SanitizeRepoFlags ([cd0e13c](https://github.com/garethgeorge/backrest/commit/cd0e13c27f8e98260c4dd1e1a322969670da0ee9))
* pass --no-lock when listing snapshots ([cf23311](https://github.com/garethgeorge/backrest/commit/cf233114d1314986fe45142796ecbadee2637f8e)), closes [#664](https://github.com/garethgeorge/backrest/issues/664)
* polish operation delete i18n, auth hint, S3 tooltip, and exclude autocomplete ([5b8c453](https://github.com/garethgeorge/backrest/commit/5b8c45372f92f4da41ea8c0478f21b512560c3e4)), closes [#1319](https://github.com/garethgeorge/backrest/issues/1319) [#1344](https://github.com/garethgeorge/backrest/issues/1344) [#764](https://github.com/garethgeorge/backrest/issues/764) [#1085](https://github.com/garethgeorge/backrest/issues/1085)
* preserve live sync status after deleting and re-pairing peer ([4956569](https://github.com/garethgeorge/backrest/commit/49565694ba1ffda0eaa326ddc95d1ff6adab73da)), closes [#1363](https://github.com/garethgeorge/backrest/issues/1363)
* preserve query parameters when appending healthchecks paths ([6741d7e](https://github.com/garethgeorge/backrest/commit/6741d7e282fef4c436ee17e99b1adac2beb7d6d8)), closes [#680](https://github.com/garethgeorge/backrest/issues/680)
* preserve valid queued one-off tasks across queue resets and invoke callbacks on cancellation ([83e198e](https://github.com/garethgeorge/backrest/commit/83e198e15e81a41b5d2604d859851a1c9cbf6445)), closes [#1436](https://github.com/garethgeorge/backrest/issues/1436)
* prevent snapshot tree remount on modal open and close ([cd686e3](https://github.com/garethgeorge/backrest/commit/cd686e3c022da82280f272eab0fce43989921fd0)), closes [#1158](https://github.com/garethgeorge/backrest/issues/1158) [#1233](https://github.com/garethgeorge/backrest/issues/1233)
* probe ssh stderr directly when restic sftp startup drops stderr ([e514c9f](https://github.com/garethgeorge/backrest/commit/e514c9f337189f519c335bf6875fd65f6c6cabd6))
* propagate hook context, bound response reads, and simplify hook parsing ([ee2e1dc](https://github.com/garethgeorge/backrest/commit/ee2e1dc04385a68c33d012cee0cef225cb18c070))
* put status text in disabled menu item on macos ([#1317](https://github.com/garethgeorge/backrest/issues/1317)) ([869f23a](https://github.com/garethgeorge/backrest/commit/869f23a9067194a7d294cf843ecb4ca36bc9e569))
* quit tray on graceful shutdown ([#1295](https://github.com/garethgeorge/backrest/issues/1295)) ([fd8b2b2](https://github.com/garethgeorge/backrest/commit/fd8b2b2df44fbf9da72f9364a67a7326e06f3ffe))
* reconcile summary dashboard snapshots, stats fallback, and retention ([925b985](https://github.com/garethgeorge/backrest/commit/925b9856f495725ab84a34a06cc12d6dea23a53f)), closes [#1379](https://github.com/garethgeorge/backrest/issues/1379) [#1305](https://github.com/garethgeorge/backrest/issues/1305) [#1307](https://github.com/garethgeorge/backrest/issues/1307) [#1257](https://github.com/garethgeorge/backrest/issues/1257)
* recover automatically from sqlite oplog corruption on startup ([49d3bdf](https://github.com/garethgeorge/backrest/commit/49d3bdff57e782c620ae2007579b4f5336f358b8)), closes [#1174](https://github.com/garethgeorge/backrest/issues/1174)
* **release:** pass -R to gh release upload in upload-macos-release ([#1488](https://github.com/garethgeorge/backrest/issues/1488)) ([805ab50](https://github.com/garethgeorge/backrest/commit/805ab50ed5fb5f8a060011655cd1ab59011d19f9))
* **release:** sign and notarize macOS CLI binaries natively on macos-latest ([#1487](https://github.com/garethgeorge/backrest/issues/1487)) ([32922ac](https://github.com/garethgeorge/backrest/commit/32922acd951d51e8e76582a5864704d61c9e8485))
* reload multihost peer state on config changes and retain pairing tokens ([93bff9d](https://github.com/garethgeorge/backrest/commit/93bff9d82cafa4bf78a28fdb304f3f2216acd07e)), closes [#1363](https://github.com/garethgeorge/backrest/issues/1363)
* remove raw config JSON dump from deleted repo fallback ([865de4c](https://github.com/garethgeorge/backrest/commit/865de4c1f04344fb308a0eadf20f065a98ac2b6b))
* restrict sqlite oplog auto-quarantine to SQLITE_CORRUPT and SQLITE_NOTADB ([4d1f20d](https://github.com/garethgeorge/backrest/commit/4d1f20d6e05f33553f119365d74c8f032bd052c0))
* retain backup history in dashboard when snapshots are forgotten ([8850b19](https://github.com/garethgeorge/backrest/commit/8850b197d517127e59acf9629ddff132f090b7bc)), closes [#1304](https://github.com/garethgeorge/backrest/issues/1304)
* rm deprecated import github.com/ncruces/go-sqlite3/embed ([#1293](https://github.com/garethgeorge/backrest/issues/1293)) ([626156c](https://github.com/garethgeorge/backrest/commit/626156cd8e15745b84bfe86099457d9db8372c5d))
* **secret:** enforce strict variable expansion and warn in password inputs ([#1483](https://github.com/garethgeorge/backrest/issues/1483)) ([2b447be](https://github.com/garethgeorge/backrest/commit/2b447be7f1b3289d21a7fbd5614f4f36ad855da3))
* shell-escape untrusted error and snapshot fields in command hooks ([c4a1689](https://github.com/garethgeorge/backrest/commit/c4a1689ae2b76b8279f97d0aed5e82971f6c5f85)), closes [#1407](https://github.com/garethgeorge/backrest/issues/1407)
* show dashboard backup history and status for backups older than 30 days ([0f8365f](https://github.com/garethgeorge/backrest/commit/0f8365f9c6e43d9c0e2c5ce6ab58394e927d959c)), closes [#1414](https://github.com/garethgeorge/backrest/issues/1414)
* simplified workaround to long polling connection limits, avoids issues with suspended tabs on mobile ([148ba12](https://github.com/garethgeorge/backrest/commit/148ba12c12a7a4fef6d3c6c8e675ca2c5e7d3635))
* skip io_nice when ionice is unavailable instead of failing ([#1461](https://github.com/garethgeorge/backrest/issues/1461)) ([949cd9f](https://github.com/garethgeorge/backrest/commit/949cd9f08f9dd81750941e8a2ffec3db8bc97b84))
* skip rclone selfupdate on linux/arm/v6 ([791eba7](https://github.com/garethgeorge/backrest/commit/791eba7326522496da71ab7e9b51327df917126d)), closes [#1450](https://github.com/garethgeorge/backrest/issues/1450)
* skip unreachable auto-initialize repos on startup ([c3b9241](https://github.com/garethgeorge/backrest/commit/c3b92414b6ae8c35c4b3dc67508971ece4760d32))
* support custom install binary directory and read-only /usr fallback ([2a94a86](https://github.com/garethgeorge/backrest/commit/2a94a8673dfc6c4363ee7676b8a68cd08ae5e46d)), closes [#1427](https://github.com/garethgeorge/backrest/issues/1427)
* support sftp-only remotes, ssh config aliases, and custom sftp flags ([ca6610a](https://github.com/garethgeorge/backrest/commit/ca6610a3a37f8008c36a50290c0e77bd4ed90815)), closes [#1134](https://github.com/garethgeorge/backrest/issues/1134)
* swap to hashicorp/cronexpr for backend cronexpr parsing which supports more syntax ([3dc2825](https://github.com/garethgeorge/backrest/commit/3dc28258f790c2184641b3f3475b1748cd3f3204))
* **sync:** deduplicate multihost index snapshots and rank backup display op ([#1476](https://github.com/garethgeorge/backrest/issues/1476)) ([a7130d2](https://github.com/garethgeorge/backrest/commit/a7130d2f80ad82a221aaf1c0b0502882a5c50156))
* synchronize restic repo existence and init state checks ([2dfa6b1](https://github.com/garethgeorge/backrest/commit/2dfa6b10d41b2c3c36207999df8f83dbc4c1fa14))
* **webui:** fix container picker checkboxes and long image name overflow ([#1486](https://github.com/garethgeorge/backrest/issues/1486)) ([2d0a211](https://github.com/garethgeorge/backrest/commit/2d0a21112b09ceef2bb9a20feb34ecbfc9915670))
* **webui:** snap stats chart tooltip to real data timestamps ([#1471](https://github.com/garethgeorge/backrest/issues/1471)) ([b5b24d0](https://github.com/garethgeorge/backrest/commit/b5b24d079971ef31970aa1b8e47098894186c8e0))

## [1.14.1](https://github.com/garethgeorge/backrest/compare/v1.14.0...v1.14.1) (2026-07-12)


### Bug Fixes

* downloading files from a snapshot can fail if repoID has changed ([cbca7a7](https://github.com/garethgeorge/backrest/commit/cbca7a7a50bac756eeebb5f1a75c465c38390f93))
* per-plan retention silently skipped when repo forget policy schedule is disabled ([2f46c61](https://github.com/garethgeorge/backrest/commit/2f46c61793cd5401ea274e7d94901084ff2766b5))
* scheduled forget silently skipped and hidden from operation log ([18303db](https://github.com/garethgeorge/backrest/commit/18303dbe3139379996fff545e7acf82b9d84d80e))

## [1.14.0](https://github.com/garethgeorge/backrest/compare/v1.13.0...v1.14.0) (2026-07-12)


### Features

* add translations for Korean and Polish ([f158f4a](https://github.com/garethgeorge/backrest/commit/f158f4aaa404e162844376e0ad6c8d7fa51e2cd2))
* **tray:** reflect backup status in the tray icon ([#1255](https://github.com/garethgeorge/backrest/issues/1255)) ([63ab468](https://github.com/garethgeorge/backrest/commit/63ab46858f31efb1cc69e422f1a44a5bfbb4cbd1))
* **webui:** reassurance-first redesign of the summary dashboard ([#1258](https://github.com/garethgeorge/backrest/issues/1258)) ([9b1760a](https://github.com/garethgeorge/backrest/commit/9b1760a8e5b16b7a40c14642ca699da24d15ab4b))


### Bug Fixes

* allow multihost sync to use real h2 (rather than h2c) when using https ([d641593](https://github.com/garethgeorge/backrest/commit/d6415931422cb0fb3bd6d14fbe11c37bd97ccf1b))
* apply bug fixes found by e2e webui tests ([b4fb7ad](https://github.com/garethgeorge/backrest/commit/b4fb7adb262b1b920cffd8a45fed9b53b9df82ff))
* batch of webui fixes, update webui deps, apply formatter, and regen protos ([03e69c9](https://github.com/garethgeorge/backrest/commit/03e69c98dddb1db49673917289f1f5b192d73117))
* dashboard displays 'overdue' missed backups ([bfe5712](https://github.com/garethgeorge/backrest/commit/bfe57127396ddb517d9aa18c2cd90a296367a629))
* deflake syncapi test race between sendManfiest and oplog subscription ([0e31b76](https://github.com/garethgeorge/backrest/commit/0e31b76f54648be0d066b72f8fb6f8306ee9c1f1))
* http/1.1 limit on long polling connections prevents &gt;3 tabs from receiving operation streams ([ff16822](https://github.com/garethgeorge/backrest/commit/ff16822e3e2fa16520f411f74121c75e88bc21f6))
* more summary dashboard bug fixes ([222aa1c](https://github.com/garethgeorge/backrest/commit/222aa1caf7d653aeefd53b905973dcd4e615883d))
* more summary dashboard UI refinements ([800a985](https://github.com/garethgeorge/backrest/commit/800a98551dca6e0c0eb53dd3d5ed72186c18ea3c))
* per-plan retention disabled when repo forgetPolicy schedule is disabled ([39d9a3d](https://github.com/garethgeorge/backrest/commit/39d9a3d34587afb91d865b921a686c7cc52e967f))
* **restore:** restore single file with [ or ] in name on Windows ([#1254](https://github.com/garethgeorge/backrest/issues/1254)) ([91d76ac](https://github.com/garethgeorge/backrest/commit/91d76acfe1a851e892eec3320338b591f96de855))
* set proper path to allow using rclone from brew install ([#1222](https://github.com/garethgeorge/backrest/issues/1222)) ([3c16096](https://github.com/garethgeorge/backrest/commit/3c160963db94fa5c406997e9c71bb4f93a91d526))
* strip double quotes from sftp.args flags to prevent restic parse error ([#1237](https://github.com/garethgeorge/backrest/issues/1237)) ([ccddf37](https://github.com/garethgeorge/backrest/commit/ccddf37437a800f8fc928412d4051895c9e8aab3))
* sync errors due to buffer reuse when streaming large batches of operation data ([680df5e](https://github.com/garethgeorge/backrest/commit/680df5e85c769c2b8d7ddbad4b382da257415646))
* toaster ui text isn't selectable ([058b4a0](https://github.com/garethgeorge/backrest/commit/058b4a0e6c77e241c686504d81180953d09d9b6d))
* tray status icon behavior with respect to pending operations ([4d675d1](https://github.com/garethgeorge/backrest/commit/4d675d18aa52fbecb0649ee9c90293f42b7d37ed))
* update backresthandler's SummaryDashboard endpoint to support new summary view ([53eb340](https://github.com/garethgeorge/backrest/commit/53eb340adaf6d6267824ce99c0791c2c2b47b401))
* update translations ([3c1953e](https://github.com/garethgeorge/backrest/commit/3c1953e01b003c0049c4171c870e7d5e5322e244))
* use filepath.Join everywhere for windows compatibility ([6d5d800](https://github.com/garethgeorge/backrest/commit/6d5d80050dc358f7e7db1263e807cfdba4b3c0b2))
* **webui:** retry initial config load before failing to the error screen ([#1265](https://github.com/garethgeorge/backrest/issues/1265)) ([5bebac3](https://github.com/garethgeorge/backrest/commit/5bebac3bcd12a945946030af2ecbd7a8cbc8ed52))
* work on tech debt cleanup ([58b83c0](https://github.com/garethgeorge/backrest/commit/58b83c0d4b167cc748969c17192b2beb9a18d68e))

## [1.13.0](https://github.com/garethgeorge/backrest/compare/v1.12.1...v1.13.0) (2026-05-04)


### Features

* apply multihost sync refinements found in validation pass ([5053371](https://github.com/garethgeorge/backrest/commit/50533716b1bae5a6a05d18046426990905b217b5))
* experimental multihost sync ([#1204](https://github.com/garethgeorge/backrest/issues/1204)) ([b98b1dc](https://github.com/garethgeorge/backrest/commit/b98b1dc3ccfb0f810259ae3e1e00366da7b0eee5))
* macOS and linux tray binaries ([#1163](https://github.com/garethgeorge/backrest/issues/1163)) ([87d7623](https://github.com/garethgeorge/backrest/commit/87d76231bc1c069e773758ebb8cb348425551e6a))


### Bug Fixes

* Alpine Docker images for arm/v6 and arm/v7 architectures ([#1165](https://github.com/garethgeorge/backrest/issues/1165)) ([4ebc22b](https://github.com/garethgeorge/backrest/commit/4ebc22b7d1e73bae14e2c68720b2ca1bf015f664))
* always allow CORS OPTIONS requests even behind authenticated endpoints ([#1194](https://github.com/garethgeorge/backrest/issues/1194)) ([12008e5](https://github.com/garethgeorge/backrest/commit/12008e532400cefc0680ba619761be4ddc8c5533))
* config migration bug w.r.t. multihost sync ([75cbd68](https://github.com/garethgeorge/backrest/commit/75cbd6851683f6b7a0057e97eb5f650c2befd3b4))
* improve install.sh on macOS and linux ([cd6c5ed](https://github.com/garethgeorge/backrest/commit/cd6c5ed5f343f2adc507b462f4f3da2b6f4a0509))
* improve vite bundle splitting to avoid large bundles ([a922d0a](https://github.com/garethgeorge/backrest/commit/a922d0a20bf7d99837cfae521ec4c0844c0e0615))
* minor windows installer fixes ([5b83453](https://github.com/garethgeorge/backrest/commit/5b83453a31b3e65f0e716932103e3cddc2cf3ace))
* optimize backrest ui performance ([#1195](https://github.com/garethgeorge/backrest/issues/1195)) ([8e9470c](https://github.com/garethgeorge/backrest/commit/8e9470c954ee0547a4a998b24fe36b6c80453f36))
* post PQ safe transport for syncapi ([#1216](https://github.com/garethgeorge/backrest/issues/1216)) ([aed0073](https://github.com/garethgeorge/backrest/commit/aed007385fbc1ed498a73b10c8e88e8eddc34105))
* refine backrest SFTP UI ([#1193](https://github.com/garethgeorge/backrest/issues/1193)) ([88f0fbc](https://github.com/garethgeorge/backrest/commit/88f0fbc7aab4bfaa89cebd65c8c9cee153683d84))
* refine config validation policies ([b7e9448](https://github.com/garethgeorge/backrest/commit/b7e9448cbb56c52254be3357e40651d549326d5f))
* RESTIC_PASSWORD env shold not take precedent over repo passwords ([#1192](https://github.com/garethgeorge/backrest/issues/1192)) ([27e1d18](https://github.com/garethgeorge/backrest/commit/27e1d189ab8ccce08d99e0167d322c6d2731187d))
* show repo URI in sidebar tooltip instead of repo ID ([#1209](https://github.com/garethgeorge/backrest/issues/1209)) ([7e064a2](https://github.com/garethgeorge/backrest/commit/7e064a275c039d226c09a5a0522488b8fb1e6edc))
* wrong order of parameters in task name ([#1168](https://github.com/garethgeorge/backrest/issues/1168)) ([b3edd06](https://github.com/garethgeorge/backrest/commit/b3edd06a27745674327215396dfe0e85fa13100b))

## [1.12.1](https://github.com/garethgeorge/backrest/compare/v1.12.0...v1.12.1) (2026-03-11)


### Features

* add new translation strings and expand Japanese language translations ([#1120](https://github.com/garethgeorge/backrest/issues/1120)) ([7f050d2](https://github.com/garethgeorge/backrest/commit/7f050d2fae6ab6a2a26b53de0dbac2043ee1cddb))


### Bug Fixes

* allow --stdin-from-command flag to be used ([c603f00](https://github.com/garethgeorge/backrest/commit/c603f0010e995f9680befdd37244700ec2f43336))
* condition snapshot start hook may not run if repo is unreachable and autounlock is enabled ([cd72b7f](https://github.com/garethgeorge/backrest/commit/cd72b7f8a94f830cf0a1365547d1ac47bc37a738))
* disable strict sftp trust / known host checking ([1bad3d0](https://github.com/garethgeorge/backrest/commit/1bad3d088792e80fc4c0c29d58b3f503a224c7e3))
* ensure that docker images package the latest rclone ([#1128](https://github.com/garethgeorge/backrest/issues/1128)) ([4734bc2](https://github.com/garethgeorge/backrest/commit/4734bc21b7940775d69920b1ca9a48e031763d71))
* increase bufio's max buffer size to handle large json lines for big repos ([bebe608](https://github.com/garethgeorge/backrest/commit/bebe60850566c603eb37659daf89b853ffdc9f63))
* reduce occurrence of benign 'API error reconnecting' warnings ([d4594cc](https://github.com/garethgeorge/backrest/commit/d4594cc6954820c9df2f1f87408853562aefbe84))
* snap operation details to view port when scrolling through a large operation tree ([7344541](https://github.com/garethgeorge/backrest/commit/7344541588ea4cc9fe1fbcd404430d09558d4321))
* support for linux/arm/v7 ([#1151](https://github.com/garethgeorge/backrest/issues/1151)) ([96d6dff](https://github.com/garethgeorge/backrest/commit/96d6dffabc29cfdaf4c1c3c90c448e2ce8408608))
* use LLM to generate more consistent translations ([#1103](https://github.com/garethgeorge/backrest/issues/1103)) ([0199440](https://github.com/garethgeorge/backrest/commit/0199440780418177452f0c9fcad945a549f8f95f))


### Miscellaneous Chores

* set next release version to 1.12.1 ([9e5d795](https://github.com/garethgeorge/backrest/commit/9e5d795efb5d91276729c9e54f4f5cceee27e148))

## [1.12.0](https://github.com/garethgeorge/backrest/compare/v1.11.2...v1.12.0) (2026-02-22)


### Features

* add a --from-source option to install.sh to build backrest locally ([b1d5403](https://github.com/garethgeorge/backrest/commit/b1d5403e1fcdbd827c5c9c33f91f26021522273f))
* add Dry Run Backup action ([#1098](https://github.com/garethgeorge/backrest/issues/1098)) ([4063d8f](https://github.com/garethgeorge/backrest/commit/4063d8fafcf00e59ab259556002abc63e51fa20c))
* add japanese ([#1114](https://github.com/garethgeorge/backrest/issues/1114)) ([92b8254](https://github.com/garethgeorge/backrest/commit/92b82546b8c0d604c9bdaaab75ca0b171f788880))
* SFTP configuration UI (enabled for `sftp:` URIs) with support for SSH key bootstrapping ([#961](https://github.com/garethgeorge/backrest/issues/961)) ([3250ff4](https://github.com/garethgeorge/backrest/commit/3250ff481d3c8f5da4e38ab0b0c896e7608f8716))


### Bug Fixes

* enable systemd unit, change rc service ([#1113](https://github.com/garethgeorge/backrest/issues/1113)) ([ec4764c](https://github.com/garethgeorge/backrest/commit/ec4764c9097dd1441a95e573f813429b3d112ce1))
* spanish translations improved with context and standardized ([#1117](https://github.com/garethgeorge/backrest/issues/1117)) ([844ed1d](https://github.com/garethgeorge/backrest/commit/844ed1db331cbb29b754378820de71769caa5510))
* stricter cronexpr validation ([45d980b](https://github.com/garethgeorge/backrest/commit/45d980b16ef7901cc31a5a870202219344ffa41d))
* tooltips and section headers for check and prune policies ([9130539](https://github.com/garethgeorge/backrest/commit/91305396f8647458525ac71b80e219616b5a4346))
* use cmd.SysProcAttr.HideWindow to spawn background processes on Windows ([#1101](https://github.com/garethgeorge/backrest/issues/1101)) ([7638b5f](https://github.com/garethgeorge/backrest/commit/7638b5f2dc82d003eccc16a585d45bb293744a39))

## [1.11.2](https://github.com/garethgeorge/backrest/compare/v1.11.1...v1.11.2) (2026-01-27)


### Bug Fixes

* add a --version flag which prints the current backrest version info ([ef3ea4a](https://github.com/garethgeorge/backrest/commit/ef3ea4aacbb7bbb7fbdf43c73e05bbbf046a86b1))
* add expansion of recent nodes in operation tree ([4102853](https://github.com/garethgeorge/backrest/commit/410285395a6d4e081133fdfb96a728ddf51e0f58))
* add settings ui preference for language ([e0c5511](https://github.com/garethgeorge/backrest/commit/e0c55112383041b8f927907c47a4cf455301ec46))
* bundle restic into windows installer ([#1072](https://github.com/garethgeorge/backrest/issues/1072)) ([a4aab03](https://github.com/garethgeorge/backrest/commit/a4aab035e30b8fa70f1a6a6b5d05ff9631145ac4))
* correctly display previously selected clock value ([811e91f](https://github.com/garethgeorge/backrest/commit/811e91ff088b8b651367d8e908426138181e377c))
* display well formatted language names in settings panel ([3c5682a](https://github.com/garethgeorge/backrest/commit/3c5682ae70992d6d8e8b217a6418eb6179e324d2))
* improve Russian UI localization wording and consistency ([#1068](https://github.com/garethgeorge/backrest/issues/1068)) ([3ee7f20](https://github.com/garethgeorge/backrest/commit/3ee7f20eb62092e020f2e0bfb982846116e8b793))
* keep the current repo / plan visibly selected in the side nav ([e222ec0](https://github.com/garethgeorge/backrest/commit/e222ec02802ddf9faed132af1f10616f408a4639))
* llm generated translation fixes ([4934031](https://github.com/garethgeorge/backrest/commit/4934031570cd7d1364e0c63ed6ba3950a39ab0c9))
* minor update in Italian translations - it.json ([#1069](https://github.com/garethgeorge/backrest/issues/1069)) ([0247c41](https://github.com/garethgeorge/backrest/commit/0247c41bb5282bd3e124dcfb0d894bee37b53f28))
* prerendering expensive children in accordion ([d772dce](https://github.com/garethgeorge/backrest/commit/d772dce5fab7a8617516afdb0949feb31c2e8848))
* properly format filename in downloadhandler ([70a0bfc](https://github.com/garethgeorge/backrest/commit/70a0bfc72b6ea081bbe2b6c1beb20940befab5ba))
* truncate too long repo/plan names ([#1084](https://github.com/garethgeorge/backrest/issues/1084)) ([27697c0](https://github.com/garethgeorge/backrest/commit/27697c09cc3fd7c99181031a765c17d2eb5259b9))
* update German translations for backrest messages ([#1081](https://github.com/garethgeorge/backrest/issues/1081)) ([ce57682](https://github.com/garethgeorge/backrest/commit/ce5768298e5e1cdab836f498bf0ba65eec2e37ff))

## [1.11.1](https://github.com/garethgeorge/backrest/compare/v1.11.0...v1.11.1) (2026-01-16)


### Bug Fixes

* Revert "fix: use .dotlk build tag for github.com/ncruces/go-sqlite3 to expand platform compatibility" ([85b52f0](https://github.com/garethgeorge/backrest/commit/85b52f02b973d415ff20a2727ef30b64fb957995))

## [1.11.0](https://github.com/garethgeorge/backrest/compare/v1.10.1...v1.11.0) (2026-01-16)


### Features

* dual publish docker images to ghcr.io (github container registry) and dockerhub ([1b4b4b1](https://github.com/garethgeorge/backrest/commit/1b4b4b1e9aec9273f66f09d6df20c0988d3c3af8))
* localization support ([#1029](https://github.com/garethgeorge/backrest/issues/1029)) ([4c95556](https://github.com/garethgeorge/backrest/commit/4c955565737191d3879a40cf2abd0933482ed43c))
* overhaul backrest UI using chakra  ([#1034](https://github.com/garethgeorge/backrest/issues/1034)) ([cedb7f8](https://github.com/garethgeorge/backrest/commit/cedb7f85f5791629d3bfa2ab67187d811126d79e))


### Bug Fixes

* allow browsing snapshots while repo is locked ([3850b8f](https://github.com/garethgeorge/backrest/commit/3850b8fed73ebdd9a63474939d128368cfb88b03))
* can't browse snapshots of repos removed and readded under a different name ([259af2e](https://github.com/garethgeorge/backrest/commit/259af2e4290a32459a3e8dd94b6dc9cd7c2e0882))
* CONDITION_ANY_ERROR does not trigger notification when backup target unreachable ([4c8e507](https://github.com/garethgeorge/backrest/commit/4c8e5076657fc1c9259fb46c585ebbfb2b9d22b0))
* don't open a visible shell when running hooks on windows ([39e0b23](https://github.com/garethgeorge/backrest/commit/39e0b23f0d3ae8bb359c70eb14d55b16f06df357))
* FormatSizeBytes reports incorrect sizes with fractional-gigabytes. ([#1006](https://github.com/garethgeorge/backrest/issues/1006)) ([3d15793](https://github.com/garethgeorge/backrest/commit/3d15793b693ccbdb2f1f5378e5e8ad7fec3604cf))
* fr.json - French translation ([#1055](https://github.com/garethgeorge/backrest/issues/1055)) ([8b99ec1](https://github.com/garethgeorge/backrest/commit/8b99ec116873595ef924519d9bf489561a692a82))
* install.sh should start the systemd / openrc services after installation ([#975](https://github.com/garethgeorge/backrest/issues/975)) ([039274e](https://github.com/garethgeorge/backrest/commit/039274e1f2c8928626de4e308d353914e2b07e2e))
* it.json - Italian translation improvements ([#1031](https://github.com/garethgeorge/backrest/issues/1031)) ([4053b88](https://github.com/garethgeorge/backrest/commit/4053b88e7522684a75f4ff69870b156d0255d08f))
* loading progress indicators, fixed login layout ([90e1401](https://github.com/garethgeorge/backrest/commit/90e1401cbdb28e3cb463df848d2cf475bdbc8fd9))
* more UI refinements ([9bcf8fb](https://github.com/garethgeorge/backrest/commit/9bcf8fb5676a3663ac42940b3d64109df12d4c91))
* multihost sync refinements ([#830](https://github.com/garethgeorge/backrest/issues/830)) ([93becf3](https://github.com/garethgeorge/backrest/commit/93becf3e328be1ae132a3c386c204c97648fa6cd))
* prevent renaming users after creation, remove and readd instead ([5f14f3c](https://github.com/garethgeorge/backrest/commit/5f14f3c3f5579fec83be04f10ae500d5480b341c))
* restore may include ambiguous files ([#1057](https://github.com/garethgeorge/backrest/issues/1057)) ([ecef46e](https://github.com/garethgeorge/backrest/commit/ecef46e08c655c83590f59278475af313332a6e7))
* single column layout for item errors in backup details ([003010c](https://github.com/garethgeorge/backrest/commit/003010c81b3c5bb3ba81502fcb718d25df39c764))
* slightly improve schedule layout and minor ui bug fixes ([64abe7c](https://github.com/garethgeorge/backrest/commit/64abe7c8b13a36641c8dce1877d0c69b442f7b17))
* snapshot browser can download paths conaining spaces and special chars ([5585c20](https://github.com/garethgeorge/backrest/commit/5585c207c957cd3a821c0dc069032c77e136579e))
* sqlitestore creates backups periodically and prior to running database migrations or schema migrations ([5c93d99](https://github.com/garethgeorge/backrest/commit/5c93d99a404fa028a7a5a37ec39b19d13d34b736))
* use .dotlk build tag for github.com/ncruces/go-sqlite3 to expand platform compatibility ([3d4cc38](https://github.com/garethgeorge/backrest/commit/3d4cc3806c6145650d1dd08e1343ae7ab8b62fca))
* zh.json - Simplified Chinese translation ([#1032](https://github.com/garethgeorge/backrest/issues/1032)) ([f7d4d5c](https://github.com/garethgeorge/backrest/commit/f7d4d5c3ed4ad3a5be602d42f57cc19295797440))

## [1.10.1](https://github.com/garethgeorge/backrest/compare/v1.10.0...v1.10.1) (2025-10-31)


### Bug Fixes

* database migration fails for some users due to legacy repo_guids ([3a58090](https://github.com/garethgeorge/backrest/commit/3a58090646d0fd00c5485864d3462cf6158824c8))
* set --windows-tray=true by default ([5b3d23b](https://github.com/garethgeorge/backrest/commit/5b3d23b42276f23180728695fbc23f94a840a103))

## [1.10.0](https://github.com/garethgeorge/backrest/compare/v1.9.2...v1.10.0) (2025-10-31)


### Features

* add telegram notification hook ([#963](https://github.com/garethgeorge/backrest/issues/963)) ([b2b206e](https://github.com/garethgeorge/backrest/commit/b2b206e5351a39c9ea0323803728b0f4bcc442cc))
* allow direct downloading files and folders through backrest webui without restoring first ([#921](https://github.com/garethgeorge/backrest/issues/921)) ([d9b7715](https://github.com/garethgeorge/backrest/commit/d9b77155f3ea8b4bd44d78d3f2489e53fd4a0e6d))


### Bug Fixes

* avoid shared cache memory databases ([#926](https://github.com/garethgeorge/backrest/issues/926)) ([e8e9429](https://github.com/garethgeorge/backrest/commit/e8e94295ccc8890c048b9d8808f1ca9a5de775ce))
* getOperationEvents use create EmptySchema not javascript empty object ([#951](https://github.com/garethgeorge/backrest/issues/951)) ([ecf74f9](https://github.com/garethgeorge/backrest/commit/ecf74f9112ee51268c56f82ccb68798c37633a73))
* improve JSON parsing resilience ([#928](https://github.com/garethgeorge/backrest/issues/928)) ([e41c357](https://github.com/garethgeorge/backrest/commit/e41c357d30bd8aa16a1ee209e3fdc42f1d3dc87a))
* merge windows tray functionality into backrest.exe for single binary install on windows ([#903](https://github.com/garethgeorge/backrest/issues/903)) ([3ccb883](https://github.com/garethgeorge/backrest/commit/3ccb883b2f47880017dcb0dd3383cfdf58836929))
* remove scheduled task time limit for Windows 2012 ([#899](https://github.com/garethgeorge/backrest/issues/899)) ([6cf7df2](https://github.com/garethgeorge/backrest/commit/6cf7df23b89c4317ec75f6b3a271a6b9c19aae78))
* restic process should run in the background on windows ([20bd9a4](https://github.com/garethgeorge/backrest/commit/20bd9a49e4ed4dc64176b581f1210d80400acded))
* support backrest installation as an openrc service ([#947](https://github.com/garethgeorge/backrest/issues/947)) ([32ead81](https://github.com/garethgeorge/backrest/commit/32ead816229cf748c783fef9eed03a8407841450))
* update css to actually center elements having class `.float-center-right` ([#931](https://github.com/garethgeorge/backrest/issues/931)) ([2ced790](https://github.com/garethgeorge/backrest/commit/2ced7903402c5346c9dc6189fe083ff3fc493ef0))
* update restic version to 0.18.1 ([#910](https://github.com/garethgeorge/backrest/issues/910)) ([b34ea4c](https://github.com/garethgeorge/backrest/commit/b34ea4c5987d9c93f36e37bcf4d8cd517b4420ac))
* use default locale for formatting dates ([#950](https://github.com/garethgeorge/backrest/issues/950)) ([c4d333e](https://github.com/garethgeorge/backrest/commit/c4d333e0ed2e299be7c6e6f6692b0da01900d142))

## [1.9.2](https://github.com/garethgeorge/backrest/compare/v1.9.1...v1.9.2) (2025-08-28)


### Bug Fixes

* 'items' shows the total number of flows under the parent node rather than immediate decendents ([16e6ede](https://github.com/garethgeorge/backrest/commit/16e6edef9dc2af29430520caad503ca0a476cd78))
* auto expand parents of pending and in-progress operations in tree view ([3d97894](https://github.com/garethgeorge/backrest/commit/3d978948bb04805481d3f1fc5bfd32457924bccf))
* backrestmon should call flag.Parse to correctly handle port overrides ([da0ac09](https://github.com/garethgeorge/backrest/commit/da0ac093f19abf9ac17cc1ce310b8461ae8bf39c))
* default env variables from the docker-compose.yml sample ([c1c4d21](https://github.com/garethgeorge/backrest/commit/c1c4d218b94ed4921813cc98cf52aea4af62dcdf))
* further improve tree view layout and display preview item counts for hidden subtrees ([fe78df3](https://github.com/garethgeorge/backrest/commit/fe78df34c6d89b4a75620e46df6a53e0b6a758da))
* improve optree view layout and performance with lazy rendering ([c84a084](https://github.com/garethgeorge/backrest/commit/c84a08475f8a55d1e7c531e596653801ba2c0225))
* modernize windows installer with Inno Setup ([#867](https://github.com/garethgeorge/backrest/issues/867)) ([dc481e5](https://github.com/garethgeorge/backrest/commit/dc481e55c8b5ded17009dc2f57eaa8946467f1f0))
* reduce overly verbose logs during backups and other operations ([ca54a06](https://github.com/garethgeorge/backrest/commit/ca54a063d9e265861a70c17120f865c3a436f880))
* restic package properly handles 'verbose_status' and 'exit_error' status types ([93f7edb](https://github.com/garethgeorge/backrest/commit/93f7edbdd7b33cab6292e49df504ddf46eea4fa0))
* rework output handling in restic pkg to improve error capturing and consistency ([a271afe](https://github.com/garethgeorge/backrest/commit/a271afe7e3e840071ee3d2d18861ccd31548db89))
* use zap logger for restic log formatting ([8c3d7ef](https://github.com/garethgeorge/backrest/commit/8c3d7ef55dde1c69f662e94f56ffa5bcc7654bb2))

## [1.9.1](https://github.com/garethgeorge/backrest/compare/v1.9.0...v1.9.1) (2025-08-06)


### Bug Fixes

* new backrest installs can't set instance ID ([7f51ef5](https://github.com/garethgeorge/backrest/commit/7f51ef51e7ee3519ec22e766007638e7a884f05a))

## [1.9.0](https://github.com/garethgeorge/backrest/compare/v1.8.1...v1.9.0) (2025-08-04)


### Features

* add arg forwarding to docker-entrypoint and backrestmon ([f52275b](https://github.com/garethgeorge/backrest/commit/f52275bab3823e0f91a9cc959b1241b3e0cc4345))
* add arg forwarding to docker-entrypoint and backrestmon ([42054f4](https://github.com/garethgeorge/backrest/commit/42054f4a22f122955e74d852833a3db217561552))
* add support for block kit slack body ([#774](https://github.com/garethgeorge/backrest/issues/774)) ([9a4e0c5](https://github.com/garethgeorge/backrest/commit/9a4e0c5c74c5cdfa3ac4d78d910fcf061f560e4c))
* allow repo url to be set from env with ${RESTIC_REPOSITORY} ([#813](https://github.com/garethgeorge/backrest/issues/813)) ([39f0c09](https://github.com/garethgeorge/backrest/commit/39f0c092e48a7340e84cf1ca5dbb9f2d47deb9b0))
* multihost sync ui ([#825](https://github.com/garethgeorge/backrest/issues/825)) ([6e0c201](https://github.com/garethgeorge/backrest/commit/6e0c20102541e587494efd49e5bead07c95c3b59))
* sync api creates and uses cryptographic identity of local instance ([#780](https://github.com/garethgeorge/backrest/issues/780)) ([eb9948b](https://github.com/garethgeorge/backrest/commit/eb9948b993ea4e64b7264446faf950cbf96c2767))
* ui tweaks to improve backup / snapshot detail readability ([eaa1143](https://github.com/garethgeorge/backrest/commit/eaa1143f57077c7591f749935fd39d19f346be09))
* **webui:** improve compression graph readability ([90b77db](https://github.com/garethgeorge/backrest/commit/90b77db05a623efe9e25b5d3bd2cc46fce55e78e))


### Bug Fixes

* add docker entrypoint to set appropriate defaults for env vars ([5bc63d4](https://github.com/garethgeorge/backrest/commit/5bc63d4b9304b80315cda28dc7246c98e588d36c))
* improve resiliance to warnings printed by restic when executing JSON commands ([5112b76](https://github.com/garethgeorge/backrest/commit/5112b7676621199517312cce3116cd2c4bdcb198))
* missing KeepLastN in scheduled retention policy ([#778](https://github.com/garethgeorge/backrest/issues/778)) ([1a9bed2](https://github.com/garethgeorge/backrest/commit/1a9bed21e2b543908dffb705d4a56d0a6b64c4fa))
* **prune:** correctly handle max-unused 0% ([fe53a60](https://github.com/garethgeorge/backrest/commit/fe53a603da186a462f57f947a091059ff22cd45e))
* race condition in taskcollectgarbage potentially prematurely deletes logs for tasks currently running ([#828](https://github.com/garethgeorge/backrest/issues/828)) ([cd5814d](https://github.com/garethgeorge/backrest/commit/cd5814d84825a5cf93b1b36de446779cd9a2ac0d))
* sometimes summary dashboard doesn't load on first viewing ([f512ffe](https://github.com/garethgeorge/backrest/commit/f512ffebe3e3c79b568ab617ece9669472d49e7f))
* **webui:** clarify retention policy descriptions ([55949a2](https://github.com/garethgeorge/backrest/commit/55949a28c5e3b03d1d06e485f4a5e01d5e734b5e))
* Windows installer ToolTipIcon Info Enum ([#799](https://github.com/garethgeorge/backrest/issues/799)) ([cd67858](https://github.com/garethgeorge/backrest/commit/cd67858a3414ee42ee0f5a99995432cd7461443c))

## [1.8.1](https://github.com/garethgeorge/backrest/compare/v1.8.0...v1.8.1) (2025-05-06)


### Bug Fixes

* --keep-last n param to mitigate loss of sub-hourly snapshots ([#741](https://github.com/garethgeorge/backrest/issues/741)) ([18354c8](https://github.com/garethgeorge/backrest/commit/18354c82692e43fbb56d1d155e50cbce4c981fae))
* batch sqlite store IO to better handle large deletes in migrations ([d7c57a8](https://github.com/garethgeorge/backrest/commit/d7c57a850671f1ecc8efa11418a6fddeaf3d9d28))
* correct bug in stats panel date format for "Total Size" stats ([658514c](https://github.com/garethgeorge/backrest/commit/658514ceb8f786af63d307ff045c238eaf8eeed5))
* handle Accept-Encoding properly for compressed webui srcs ([7930b9c](https://github.com/garethgeorge/backrest/commit/7930b9c2d9bca61ccce73c5699f0ad134f005ffb))
* improve formatting of commands printed in logs for debugability ([f5c1bb9](https://github.com/garethgeorge/backrest/commit/f5c1bb90b583f644ed79ba4a27a64ad8b15fbe01))
* limit run command output to 2MB ([01d9c9f](https://github.com/garethgeorge/backrest/commit/01d9c9f3834e39c2de0a8ebc3b51e30d46afafd6))
* rare repoPool initialization crash ([59614d8](https://github.com/garethgeorge/backrest/commit/59614d84b77d0616542170fecec90303d4b973ff))
* reduce memory overhead when downloading restic updates ([715c7cc](https://github.com/garethgeorge/backrest/commit/715c7ccf130923bc001df55b322ae898219c1a00))
* update restic install script to allow newer versions of restic if present in the path ([ceeaad4](https://github.com/garethgeorge/backrest/commit/ceeaad49891fe299b3cfb47be0aebfc81b5378fa))
* use github.com/vearutop/statigz to embed webUI srcs and improve Accept-Encoding handling ([e8297b1](https://github.com/garethgeorge/backrest/commit/e8297b1ee55be5ec9823f39bc870fb5900643a1a))
* use gitlfs to track image assets for docs ([153b43b](https://github.com/garethgeorge/backrest/commit/153b43be0a178d9886b746a72187e60ac8a73674))

## [1.8.0](https://github.com/garethgeorge/backrest/compare/v1.7.3...v1.8.0) (2025-04-02)


### Bug Fixes

* deduplicate indexed snapshots ([#716](https://github.com/garethgeorge/backrest/issues/716)) ([b3b1eef](https://github.com/garethgeorge/backrest/commit/b3b1eefe9b07dbc782ad2a519f960834be1329b3))
* glob escape some linux filename characters ([#721](https://github.com/garethgeorge/backrest/issues/721)) ([190b3bf](https://github.com/garethgeorge/backrest/commit/190b3bfd0e7debf274022b64e294204a94074d1f))
* restic outputs add newline separators between log messages ([addf49c](https://github.com/garethgeorge/backrest/commit/addf49c1f37818b5e4be05db2982a0555703fa78))
* update healthchecks hook to construct urls such that query parameters are preserved ([2a24b0a](https://github.com/garethgeorge/backrest/commit/2a24b0ad5fa3583686086e58744184fe07e3e657))


### Miscellaneous Chores

* release 1.8.0 for restic version upgrade to 0.18.0 ([ad2c357](https://github.com/garethgeorge/backrest/commit/ad2c357bc3c4d54e7290b8e6a24483a8afeba1f5))

## [1.7.3](https://github.com/garethgeorge/backrest/compare/v1.7.2...v1.7.3) (2025-03-15)


### Bug Fixes

* add missing hooks for CONDITION_FORGET_{START, SUCCESS, ERROR} ([489c6f5](https://github.com/garethgeorge/backrest/commit/489c6f5b34d39d718f4ccf62ac155826685fa8d3))
* add priority fields to gotify notifications ([#678](https://github.com/garethgeorge/backrest/issues/678)) ([ec95c4a](https://github.com/garethgeorge/backrest/commit/ec95c4a8a311f63f3c033f39c8633f50d2d47be9))
* hook errors should be shown as warnings in tree view ([9f112bc](https://github.com/garethgeorge/backrest/commit/9f112bc78d7fc9609b5832b9f665dd55c9c28714))
* improve exported prometheus metrics for task execution and status ([#684](https://github.com/garethgeorge/backrest/issues/684)) ([8bafe7e](https://github.com/garethgeorge/backrest/commit/8bafe7ea35e990377f96662fc81ccdcc34b4dda6))
* index snapshots incorrectly creates duplicate entries for snapshots from other instances  ([#693](https://github.com/garethgeorge/backrest/issues/693)) ([5ab7553](https://github.com/garethgeorge/backrest/commit/5ab755393a640090b659537de900988302d3e9ea))
* occasional truncated operation history display in repo view ([3b41d9f](https://github.com/garethgeorge/backrest/commit/3b41d9fd5bd611dd0c59bcef13a3da0e2d6f02ce))
* support AWS_SHARED_CREDENTIALS_FILE for s3 authentication ([154aef4](https://github.com/garethgeorge/backrest/commit/154aef4c9a26248ec7f09c731465647b5359a995))

## [1.7.2](https://github.com/garethgeorge/backrest/compare/v1.7.1...v1.7.2) (2025-02-16)


### Bug Fixes

* convert prometheus metrics to use `gauge` type ([#640](https://github.com/garethgeorge/backrest/issues/640)) ([8c4ddee](https://github.com/garethgeorge/backrest/commit/8c4ddeea7132fb94484dc32872e00ddd3b35e44d))
* hooks fail to populate a non-nil Plan variable for system tasks ([f119e1e](https://github.com/garethgeorge/backrest/commit/f119e1e979a464e508edcb13404691ad45ac3d64))
* incorrectly formatted total size on stats panel ([#667](https://github.com/garethgeorge/backrest/issues/667)) ([d2ac114](https://github.com/garethgeorge/backrest/commit/d2ac1146ac0d2d75ca7dc51c9db076adc7170000))
* misaligned favicon ([#660](https://github.com/garethgeorge/backrest/issues/660)) ([403458f](https://github.com/garethgeorge/backrest/commit/403458f70705258906258fa77d4668d70ac176e3))
* more robust delete repo and misc repo guid related bug fixes ([146032a](https://github.com/garethgeorge/backrest/commit/146032a9d7a66c422318461b8113d6369c6cd640))
* restore path on Windows ([#631](https://github.com/garethgeorge/backrest/issues/631)) ([1a9ecc5](https://github.com/garethgeorge/backrest/commit/1a9ecc58390957523f21c6a55c809b0bf22cf978))
* snapshot still showing after forget until page is refreshed ([0600733](https://github.com/garethgeorge/backrest/commit/060073325dbbf6cc94ce6471134efb91fe191cca))

## [1.7.1](https://github.com/garethgeorge/backrest/compare/v1.7.0...v1.7.1) (2025-01-24)


### Bug Fixes

* add favicon to webui ([#649](https://github.com/garethgeorge/backrest/issues/649)) ([dd1e18c](https://github.com/garethgeorge/backrest/commit/dd1e18c9cbe6ed6ba5788ea646fc99d50e41ce25))
* local network access on macOS 15 Sequoia ([#630](https://github.com/garethgeorge/backrest/issues/630)) ([0dd360b](https://github.com/garethgeorge/backrest/commit/0dd360b4973b9f60ba706f869a1a6eb883713afd))
* only log important messages e.g. errors or summary for backup and restore commands ([82f05d8](https://github.com/garethgeorge/backrest/commit/82f05d8b809efb1a7051947cafc75ee75fd2ba5f))
* provide an option for auto-initializing repos created externally ([#650](https://github.com/garethgeorge/backrest/issues/650)) ([99264b2](https://github.com/garethgeorge/backrest/commit/99264b2469e5f04705036173a2698e6dcef25671))
* test repo configuration button ([b3cfef1](https://github.com/garethgeorge/backrest/commit/b3cfef14057540bfb0d3d2e67f66d0bbfb6c45dc))
* test repo configuration button doesn't work ([07a1561](https://github.com/garethgeorge/backrest/commit/07a1561df7aed7265cdfc9561d7bd6a2e10deac2))
* whitespace at start of path can result in invalid restore target ([47a4b52](https://github.com/garethgeorge/backrest/commit/47a4b522636370ca19d85b7ac5e1019d5b227edc))

## [1.7.0](https://github.com/garethgeorge/backrest/compare/v1.6.2...v1.7.0) (2025-01-09)


### Features

* add a "test configuration" button to aid users setting up new repos ([#582](https://github.com/garethgeorge/backrest/issues/582)) ([1bb3cd7](https://github.com/garethgeorge/backrest/commit/1bb3cd70fd8a7eb12df19eaf8f01edb075f34d48))
* change payload for healthchecks to text ([#607](https://github.com/garethgeorge/backrest/issues/607)) ([a1e3a70](https://github.com/garethgeorge/backrest/commit/a1e3a708eb583c9c7116b9842c0fcd9a04b086af))
* cont'd windows installer refinements ([#603](https://github.com/garethgeorge/backrest/issues/603)) ([b1b7fb9](https://github.com/garethgeorge/backrest/commit/b1b7fb97077150c7fd5548625c6d790a4006df08))
* improve repo view layout when backups from multiple-instances are found ([ad5d396](https://github.com/garethgeorge/backrest/commit/ad5d39643ec74a546cb6316da620e3d3bc4c8ae6))
* initial backend implementation of multihost synchronization  ([#562](https://github.com/garethgeorge/backrest/issues/562)) ([a4b4de5](https://github.com/garethgeorge/backrest/commit/a4b4de5152a0437cc2fe88b97fe808d6ef6da75d))


### Bug Fixes

* avoid ant design url rule as it requires a tld to be present ([#626](https://github.com/garethgeorge/backrest/issues/626)) ([b3402a1](https://github.com/garethgeorge/backrest/commit/b3402a18d2026a2b5998ecdae5a9802f7b3c844a))
* int overflow in exponential backoff hook error policy ([#619](https://github.com/garethgeorge/backrest/issues/619)) ([1ff69f1](https://github.com/garethgeorge/backrest/commit/1ff69f121ae4f3455e132193dffe6c4a4fa80abd))
* ogid caching for better insert / update performance ([d9cf79b](https://github.com/garethgeorge/backrest/commit/d9cf79b48a4a1846a709a1d808ade53b17389fcc))
* rare race condition in etag cache when serving webui ([dbcaa7b](https://github.com/garethgeorge/backrest/commit/dbcaa7b4fb5abe88b9e5cb2ff21f2daad81b4ee5))
* ui bugs introduced by repo guid migration ([407652c](https://github.com/garethgeorge/backrest/commit/407652c9ef8e8b00e20d76b5fa4b681a32d27a81))

## [1.6.2](https://github.com/garethgeorge/backrest/compare/v1.6.1...v1.6.2) (2024-11-26)


### Bug Fixes

* allow 'run command' tasks to proceed in parallel to other repo operations ([3397a01](https://github.com/garethgeorge/backrest/commit/3397a011a3bbbdac2f7299ea4f869cd71b2d0a22))
* allow for deleting individual operations from the list view ([aa39ead](https://github.com/garethgeorge/backrest/commit/aa39ead0e1f223e7fe7c0ce6fe4dbbc3c3050728))
* better defaults in add repo / add plan views ([4d7be23](https://github.com/garethgeorge/backrest/commit/4d7be23e8cfd959e93f202eb52c8065446446d07))
* crash on arm32 device due to bad libc dependency version for sqlite driver ([#559](https://github.com/garethgeorge/backrest/issues/559)) ([e60a4fb](https://github.com/garethgeorge/backrest/commit/e60a4fbcd7b695b03ae5402868ae3c4795cb04c6))
* garbage collection with more sensible limits grouped by plan/repo ([#555](https://github.com/garethgeorge/backrest/issues/555)) ([492beb2](https://github.com/garethgeorge/backrest/commit/492beb29352ba5e5dc824d35dfaa58eed4422b8a))
* improve memory pressure from getlogs ([592e4cf](https://github.com/garethgeorge/backrest/commit/592e4cf9dd60eaad1a660c4d69fb4ffea79c98cd))
* improve windows installer and relocate backrest on Windows to %localappdata%\programs  ([#568](https://github.com/garethgeorge/backrest/issues/568)) ([00b0c3e](https://github.com/garethgeorge/backrest/commit/00b0c3e1d256a552aa05a8a90ae05e60d35c5c96))
* make cancel button more visible for a running operation ([51a6683](https://github.com/garethgeorge/backrest/commit/51a66839ff608fa0e3e60a6a48ca5d490628368e))
* set etag header to cache webUI source ([0642f4b](https://github.com/garethgeorge/backrest/commit/0642f4b65a11daab379708d7ed813ca8d6a2140f))
* substantially improve windows installer experience ([#578](https://github.com/garethgeorge/backrest/issues/578)) ([74eb869](https://github.com/garethgeorge/backrest/commit/74eb8692638c04f49004c8312ed57123ea4b5cc2))
* tray app infers UI port from BACKREST_PORT or --bind-address if available ([c810d27](https://github.com/garethgeorge/backrest/commit/c810d27375c39a9938ad4bde433dfe5997d56bfa))
* update resticinstaller to use the same binary name across versions and to use system restic install when possible ([5fea5fd](https://github.com/garethgeorge/backrest/commit/5fea5fdefdc2bad7fccb1f0cc0ea57fbe79bbcbb))
* use command mode when executing powershell scripts on windows ([#569](https://github.com/garethgeorge/backrest/issues/569)) ([57f9aeb](https://github.com/garethgeorge/backrest/commit/57f9aeb72a6db240824998cff91c0921c68a336a))
* webui may duplicate elements in a multi-instance repo ([bf77bab](https://github.com/garethgeorge/backrest/commit/bf77baba06c7296ade830e10238f1a02d0cea95c))

## [1.6.1](https://github.com/garethgeorge/backrest/compare/v1.6.0...v1.6.1) (2024-10-20)


### Bug Fixes

* login form has no background ([4fc28d6](https://github.com/garethgeorge/backrest/commit/4fc28d68a60721d333be96df2030ce53b04fbf55))
* stats operation occasionally runs twice in a row ([36543c6](https://github.com/garethgeorge/backrest/commit/36543c681ac1f138e4d207f96c143b1d1ffd84fe))
* tarlog migration fails on new installs ([5617f3f](https://github.com/garethgeorge/backrest/commit/5617f3fbe2aa5278c2b8b1903997980a9e2e16b0))

## [1.6.0](https://github.com/garethgeorge/backrest/compare/v1.5.1...v1.6.0) (2024-10-20)


### Features

* add a summary dashboard as the "main view" when backrest opens ([#518](https://github.com/garethgeorge/backrest/issues/518)) ([4b3c7e5](https://github.com/garethgeorge/backrest/commit/4b3c7e53d5b8110c179c486c3423ef9ff72feb8f))
* add watchdog thread to reschedule tasks when system time changes ([66a5241](https://github.com/garethgeorge/backrest/commit/66a5241de8cf410d0766d7e70de9b8f87e6aaddd))
* initial support for healthchecks.io notifications ([#480](https://github.com/garethgeorge/backrest/issues/480)) ([f6ee51f](https://github.com/garethgeorge/backrest/commit/f6ee51fce509808d8dde3d2af21d10994db381ca))
* migrate oplog history from bbolt to sqlite store ([#515](https://github.com/garethgeorge/backrest/issues/515)) ([0806eb9](https://github.com/garethgeorge/backrest/commit/0806eb95a044fd5f1da44aff7713b0ca21f7aee5))
* support --skip-if-unchanged ([afcecae](https://github.com/garethgeorge/backrest/commit/afcecaeb3064782788a4ff41fc31a541d93e844f))
* track long running generic commands in the oplog ([#516](https://github.com/garethgeorge/backrest/issues/516)) ([28c3172](https://github.com/garethgeorge/backrest/commit/28c31720f249763e2baee43671475c128d17b020))
* use react-router to enable linking to webUI pages ([#522](https://github.com/garethgeorge/backrest/issues/522)) ([fff3dbd](https://github.com/garethgeorge/backrest/commit/fff3dbd299163b916ae0c6819c9c0170e2e77dd9))
* use sqlite logstore ([#514](https://github.com/garethgeorge/backrest/issues/514)) ([4d557a1](https://github.com/garethgeorge/backrest/commit/4d557a1146b064ee41d74c80667adcd78ed4240c))


### Bug Fixes

* expand env vars in flags i.e. of the form ${MY_ENV_VAR} ([d7704cf](https://github.com/garethgeorge/backrest/commit/d7704cf057989af4ed2f03e81e46a6a924f833cd))
* gorelaeser docker image builds for armv6 and armv7 ([4fa30e3](https://github.com/garethgeorge/backrest/commit/4fa30e3f7ee7456d2bdf4afccb47918d01bdd32e))
* plan/repo settings button hard to click ([ec89cfd](https://github.com/garethgeorge/backrest/commit/ec89cfde518e3c38697e6421fa7e1bca31040602))

## [1.5.1](https://github.com/garethgeorge/backrest/compare/v1.5.0...v1.5.1) (2024-09-18)


### Bug Fixes

* **docs:** correct minor spelling and grammar errors ([#479](https://github.com/garethgeorge/backrest/issues/479)) ([df55681](https://github.com/garethgeorge/backrest/commit/df5568132b56d38f0ce155e546ff110a943ad87a))
* prunepolicy.max_unused_percent should allow decimal values ([3056203](https://github.com/garethgeorge/backrest/commit/3056203127b4ced26e69da2a7540d4b139dcd8e9))
* stats panel can fail to load when an incomplete operation is in the log ([d59c6fc](https://github.com/garethgeorge/backrest/commit/d59c6fc1bed06718c49fc87bfc5bf143a10ac5ed))
* update to newest restic bugfix release 0.17.1 ([d2650fd](https://github.com/garethgeorge/backrest/commit/d2650fdd591f2bdb08dce8fe55afaba0a5659e31))
* windows installation for restic 0.17.1 ([#474](https://github.com/garethgeorge/backrest/issues/474)) ([4da9d89](https://github.com/garethgeorge/backrest/commit/4da9d89749fd1bdfd9701c8efb83b69a7eef3395))

## [1.5.0](https://github.com/garethgeorge/backrest/compare/v1.4.0...v1.5.0) (2024-09-10)


### Features

* add prometheus metrics ([#459](https://github.com/garethgeorge/backrest/issues/459)) ([daacf28](https://github.com/garethgeorge/backrest/commit/daacf28699c18b27256cb4bf2eb3d9caf94a5ce8))
* compact the scheduling UI and use an enum for clock configuration ([#452](https://github.com/garethgeorge/backrest/issues/452)) ([9205da1](https://github.com/garethgeorge/backrest/commit/9205da1d2380410d1ccc4507008f28d4fa60dd32))
* implement 'on error retry' policy ([#428](https://github.com/garethgeorge/backrest/issues/428)) ([038bc87](https://github.com/garethgeorge/backrest/commit/038bc87070361ff3b7d9a90c075787e9ff3948f7))
* implement scheduling relative to last task execution ([#439](https://github.com/garethgeorge/backrest/issues/439)) ([6ed1280](https://github.com/garethgeorge/backrest/commit/6ed1280869bf42d1901ca09a5cc6b316a1cd8394))
* support live logrefs for in-progress operations ([#456](https://github.com/garethgeorge/backrest/issues/456)) ([bfaad8b](https://github.com/garethgeorge/backrest/commit/bfaad8b69e95e13006d3f64e6daa956dc060833c))


### Bug Fixes

* apply oplog migrations correctly using new storage interface ([491a6a6](https://github.com/garethgeorge/backrest/commit/491a6a67254e40167b6937f6844123de704d5182))
* backrest can erroneously show 'forget snapshot' button for restore entries ([bfde425](https://github.com/garethgeorge/backrest/commit/bfde425c2d03b0e4dc7c19381cb604dcba9d36e3))
* broken refresh and sizing for mobile view in operation tree ([0d01c5c](https://github.com/garethgeorge/backrest/commit/0d01c5c31773de996465574e77bc90fa64586e59))
* bugs in displaying repo / plan / activity status ([cceda4f](https://github.com/garethgeorge/backrest/commit/cceda4fdea5f6c2072e8641d33fffe160613dcf7))
* double display of snapshot ID for 'Snapshots' in operation tree ([80dbe91](https://github.com/garethgeorge/backrest/commit/80dbe91729efebe88d4ad8e9c4160d48254d0fc1))
* hide system operations in tree view ([8c1cf79](https://github.com/garethgeorge/backrest/commit/8c1cf791bbc2a5fc0ff279f9ba52d372c123f2d2))
* misc bugs in restore operation view and activity bar view ([656ac9e](https://github.com/garethgeorge/backrest/commit/656ac9e1b2f2ce82f5afd4a20a729b710d19c541))
* misc bugs related to new logref support ([97e3f03](https://github.com/garethgeorge/backrest/commit/97e3f03b78d9af644aaa9f4b2e4882514c85025a))
* misc logging improvements ([1879ddf](https://github.com/garethgeorge/backrest/commit/1879ddfa7991f44bd54d3de9d14d7b7c03472c78))
* new config validations make it harder to lock yourself out of backrest ([c419861](https://github.com/garethgeorge/backrest/commit/c4198619aa93fa216b9b2744cb7e4214e23c6ac6))
* reformat tags row in operation list ([0eb560d](https://github.com/garethgeorge/backrest/commit/0eb560ddfb46f33d8404d0e7ac200d7574f64797))
* remove migrations for fields that have been since backrest 1.0.0 ([#453](https://github.com/garethgeorge/backrest/issues/453)) ([546482f](https://github.com/garethgeorge/backrest/commit/546482f11533668b58d5f5eead581a053b19c28d))
* restic cli commands through 'run command' are cancelled when closing dialogue ([bb00afa](https://github.com/garethgeorge/backrest/commit/bb00afa899b17c23f6375a5ee23d3c5354f5df4d))
* simplify auth handling ([6894128](https://github.com/garethgeorge/backrest/commit/6894128d90c1d50c9da53276e4dd6b37c5357402))
* test fixes for windows file restore ([44585ed](https://github.com/garethgeorge/backrest/commit/44585ede613b87189c38f5cd456a109e653cdf64))
* UI quality of life improvements ([cc173aa](https://github.com/garethgeorge/backrest/commit/cc173aa7b1b9dda10cfb14ca179c9701d15f22f5))
* use 'restic restore &lt;snapshot id&gt;:<path>' for restore operations ([af09e47](https://github.com/garethgeorge/backrest/commit/af09e47cdda921eb11cab970939740adb1612af4))
* write debug-level logs to data dir on all platforms ([a9eb786](https://github.com/garethgeorge/backrest/commit/a9eb786db90f977984b13c3bda7f764d6dadbbef))

## [1.4.0](https://github.com/garethgeorge/backrest/compare/v1.3.1...v1.4.0) (2024-08-15)


### Features

* accept up to 2 decimals of precision for check % and prune % policies ([5374273](https://github.com/garethgeorge/backrest/commit/53742736f9dec217527ad50caed9a488da39ad45))
* add UI support for new summary details introduced in restic 0.17.0 ([4859e52](https://github.com/garethgeorge/backrest/commit/4859e528c73853d4597c5ef54d3054406a5c7e44))
* start tracking snapshot summary fields introduced in restic 0.17.0 ([505765d](https://github.com/garethgeorge/backrest/commit/505765dff978c5ecabe1986907b4c4c0c5112daf))
* update to restic 0.17.0 ([#416](https://github.com/garethgeorge/backrest/issues/416)) ([500f2ee](https://github.com/garethgeorge/backrest/commit/500f2ee6c0d8bcf65a37462d3d03452cd9dff817))


### Bug Fixes

* activitybar does not reset correctly when an in-progress operation is deleted ([244fe7e](https://github.com/garethgeorge/backrest/commit/244fe7edd203b566709dc7f14091865bc9ed6700))
* add condition_snapshot_success to .EventName ([#410](https://github.com/garethgeorge/backrest/issues/410)) ([c45f0f3](https://github.com/garethgeorge/backrest/commit/c45f0f3c668df44ba82e0d6faf73cfd8f39f0c2a))
* backrest should only initialize repos explicitly added through WebUI ([62a97a3](https://github.com/garethgeorge/backrest/commit/62a97a335df3858a53eba34e7b7c0f69e3875d88))
* forget snapshot by ID should not require a plan ([49e46b0](https://github.com/garethgeorge/backrest/commit/49e46b04a06eb75829df2f97726d850749e29b74))
* hide cron options for hours/minutes/days of week for infrequent schedules ([7c091e0](https://github.com/garethgeorge/backrest/commit/7c091e05973addaa35850774320f5e49fe016437))
* improve debug output when trying to configure a new repo ([11b3e99](https://github.com/garethgeorge/backrest/commit/11b3e9915211c8c4a06f9f6f0c30f07f005a0036))
* possible race condition leading to rare panic in GetOperationEvents ([f250adf](https://github.com/garethgeorge/backrest/commit/f250adf4a025dcb64cb569a8cb26fa0443b56fae))
* run list snapshots after updating repo config or adding new repo ([48626b9](https://github.com/garethgeorge/backrest/commit/48626b923ea5022d9c4f2075d5c2c1ec19089499))
* use addrepo RPC to apply validations when updating repo config ([a67c29b](https://github.com/garethgeorge/backrest/commit/a67c29b57ac7154bda87a7a460af26adacf6d11b))

## [1.3.1](https://github.com/garethgeorge/backrest/compare/v1.3.0...v1.3.1) (2024-07-12)


### Bug Fixes

* add docker-cli to alpine backrest image ([b6f9129](https://github.com/garethgeorge/backrest/commit/b6f9129d3042a3785106ecd24801a55b80b38146))
* add major and major.minor semantic versioned docker releases ([8db2578](https://github.com/garethgeorge/backrest/commit/8db2578b95d50dcd4abaac851c8a1a5b6e9bf15c))
* plan _system_ not found bug when running health operations ([c19665a](https://github.com/garethgeorge/backrest/commit/c19665ab063a32e2cb0ca73a4e0eaa4cee793601))

## [1.3.0](https://github.com/garethgeorge/backrest/compare/v1.2.1...v1.3.0) (2024-07-11)


### Features

* improve hook UX and execution model ([#357](https://github.com/garethgeorge/backrest/issues/357)) ([4d0d13e](https://github.com/garethgeorge/backrest/commit/4d0d13e39802fcf18186723372608d96b9bd58b0))


### Bug Fixes

* cannot run path relative executable errors on Windows ([c3ec9ee](https://github.com/garethgeorge/backrest/commit/c3ec9eeb4b5aa37e66ad115528b6708d438e9459))
* improve handling of restore operations ([620caed](https://github.com/garethgeorge/backrest/commit/620caed7e3570aa7f7cb5f7279c8b6bb277d95fc))
* operation tree key conflicts ([2dc5595](https://github.com/garethgeorge/backrest/commit/2dc55951d7047e395c0b770bc8e4d1a80ffd32d7))

## [1.2.1](https://github.com/garethgeorge/backrest/compare/v1.2.0...v1.2.1) (2024-07-02)


### Bug Fixes

* AddPlanModal and AddRepoModal should only be closeable explicitly ([15f92fc](https://github.com/garethgeorge/backrest/commit/15f92fcd901da8c06ebd94576b09879e68bf5bc5))
* disable sorting for excludes and iexcludes ([d7425b5](https://github.com/garethgeorge/backrest/commit/d7425b589376595999d3e3f401bb7ef77ffde991))
* github actions release flow for windows installers ([90e0656](https://github.com/garethgeorge/backrest/commit/90e0656fc41a2b90ee24d598023ccc6996a64b9c))
* make instance ID required field ([7c8ded2](https://github.com/garethgeorge/backrest/commit/7c8ded2fcc4b597e21c24f451e02cc14ba9a015c))
* operation tree UI bugs ([76ce3c1](https://github.com/garethgeorge/backrest/commit/76ce3c177b6a92c105c874e459bd57e1122b5ce8))
* restore always uses ~/Downloads path ([955771e](https://github.com/garethgeorge/backrest/commit/955771e1cc6bb7b143ef5c51ef9e1e09509f76b1))

## [1.1.0](https://github.com/garethgeorge/backrest/compare/v1.0.0...v1.1.0) (2024-06-01)


### Features

* add windows installer and tray app ([#294](https://github.com/garethgeorge/backrest/issues/294)) ([8a7543c](https://github.com/garethgeorge/backrest/commit/8a7543c7bf7f245d87fa079c477c50b333dfba37))
* support nice/ionice as a repo setting ([#309](https://github.com/garethgeorge/backrest/issues/309)) ([0c9f366](https://github.com/garethgeorge/backrest/commit/0c9f366e439b57007259a2ca305ac00733638566))
* support restic check operation ([#303](https://github.com/garethgeorge/backrest/issues/303)) ([ce42f68](https://github.com/garethgeorge/backrest/commit/ce42f68d0d563defabbaafce63313fcf3835d2dd))


### Bug Fixes

* collection of ui refresh timing bugs ([b218bc9](https://github.com/garethgeorge/backrest/commit/b218bc9409bf4a6c70da06e1f98760ff520afc37))
* improve prune and check scheduling in new repos ([c58055e](https://github.com/garethgeorge/backrest/commit/c58055ec91ccc9a8afc5d3ff402f68da00a04e66))
* release workflow ([290d018](https://github.com/garethgeorge/backrest/commit/290d018c7585a4032b5f5d7a26f06e4d74f8b5cb))
* snapshot browser on Windows ([19ed611](https://github.com/garethgeorge/backrest/commit/19ed611477186af2702fb7ba403b0bac45ccc4aa))
* UI refresh timing bugs ([ba005ae](https://github.com/garethgeorge/backrest/commit/ba005aee0beb0105948901330e9ab7f7290eec92))

## [1.0.0](https://github.com/garethgeorge/backrest/compare/v0.17.2...v1.0.0) (2024-05-20)


### ⚠ BREAKING CHANGES

* redefine hostname as a required property that maps to --host ([#256](https://github.com/garethgeorge/backrest/issues/256))

### Features

* add CONDITION_SNAPSHOT_WARNING hook triggered by any warning status at the completion of a snapshot ([f0ee20f](https://github.com/garethgeorge/backrest/commit/f0ee20f53de58e0a0a0a63137e203161d8acce4d))
* add download link to create a zip archive of restored files ([a75a5c2](https://github.com/garethgeorge/backrest/commit/a75a5c2297df4eb89235a54efd38d9539b7c15e5))
* add force kill signal handler that dumps stacks ([386f46a](https://github.com/garethgeorge/backrest/commit/386f46a090e6df28f28cbca15d992ce4ad6d5dd5))
* add seek support to join iterator for better performance ([802146a](https://github.com/garethgeorge/backrest/commit/802146a6c023779d6e5e0879994ec7dc5479e304))
* ensure instance ID is set for all operations ([65d4a1d](https://github.com/garethgeorge/backrest/commit/65d4a1df0e9e717f5f88d7c5bec37f18d877b876))
* implement 'run command' button to execute arbitrary restic commands in a repo ([fbad981](https://github.com/garethgeorge/backrest/commit/fbad981a1d3ae75c1eeebf9fd3bf4cef4f72b4c4))
* improve support for instance ID tag ([be0cdd5](https://github.com/garethgeorge/backrest/commit/be0cdd59be270e0393dc4d587bfa708c610ac0a5))
* keep a rolling backup of the last 10 config versions ([1a053f2](https://github.com/garethgeorge/backrest/commit/1a053f274846e822ecfd3c76e0d1b4860fada58a))
* overhaul task interface and introduce 'flow ID' for simpler grouping of operations ([#253](https://github.com/garethgeorge/backrest/issues/253)) ([7a10bdc](https://github.com/garethgeorge/backrest/commit/7a10bdca7b00f337a2c85780861e479b7aa35cb5))
* redefine hostname as a required property that maps to --host ([#256](https://github.com/garethgeorge/backrest/issues/256)) ([4847010](https://github.com/garethgeorge/backrest/commit/484701007ff2f7f80fff308827b1af456a78cbb9))
* support env variable substitution e.g. FOO=${MY_FOO_VAR} ([8448f4c](https://github.com/garethgeorge/backrest/commit/8448f4cc3aebd1b481fc695c2aa0d02e18689a20))
* unified scheduling model ([#282](https://github.com/garethgeorge/backrest/issues/282)) ([531cd28](https://github.com/garethgeorge/backrest/commit/531cd286d87c8004b95bfd9b4512dffccc6d500d))
* update snapshot management to track and filter on instance ID, migrate existing snapshots ([5a996d7](https://github.com/garethgeorge/backrest/commit/5a996d74b06dcf6c1439cac9134ec51ba7167c15))
* validate plan ID and repo ID ([f314c7c](https://github.com/garethgeorge/backrest/commit/f314c7cced2db23a4008622c97a27697c832c664))


### Bug Fixes

* add virtual root node to snapshot browser ([6045c87](https://github.com/garethgeorge/backrest/commit/6045c87cdf5a68afd81203602ee5827eda5af8e7))
* additional tooltips for add plan modal ([fcdf07d](https://github.com/garethgeorge/backrest/commit/fcdf07da6c330aed7fea017835cbbf56679b3749))
* adjust task priorities ([756e64a](https://github.com/garethgeorge/backrest/commit/756e64a2002aead213d67c8d37d851688af51168))
* center-right align settings icons for plans/repos ([982e2fb](https://github.com/garethgeorge/backrest/commit/982e2fb2cd84fe193a4b37bda8c21f75c8eb3382))
* concurrency issues in run command handler ([411a4fb](https://github.com/garethgeorge/backrest/commit/411a4fb6f00fd46f1fbdb0b8e3a971d016a6e0f8))
* date formatting ([b341146](https://github.com/garethgeorge/backrest/commit/b341146fce40ee8bdaf771c4c5269160198b6386))
* downgrade omission of 'instance' field from an error to a warning ([6ae82f7](https://github.com/garethgeorge/backrest/commit/6ae82f70d456c05b3ad0ab01e901be8bd01bb9eb))
* error formatting for repo init ([1a3ace9](https://github.com/garethgeorge/backrest/commit/1a3ace90141a48e949c6c796fa8445de134baa98))
* hide successful hook executions in the backup view ([65bb8ef](https://github.com/garethgeorge/backrest/commit/65bb8ef14b77cfe07c2db26e0fcc8e0bbc1a9287))
* improve cmd error formatting now that logs are available for all operations ([6eb704f](https://github.com/garethgeorge/backrest/commit/6eb704f07bfae1cfc25208bc1a20908d229f344e))
* improve concurrency handling in RunCommand ([07b0950](https://github.com/garethgeorge/backrest/commit/07b09502b9554386afa7bd4c5487f9b8da3a59bb))
* improve download speeds for restored files ([eb07931](https://github.com/garethgeorge/backrest/commit/eb079317c05946fb74a74e59592940ada9eef4ea))
* install.sh was calling systemctl on Darwin ([#260](https://github.com/garethgeorge/backrest/issues/260)) ([f6d5837](https://github.com/garethgeorge/backrest/commit/f6d58376b76707de36d851808812d6b3384e2ca9))
* minor bugs and tweak log rotation history to 14 days ([ad9a770](https://github.com/garethgeorge/backrest/commit/ad9a77029ce07a5bb7da2738b108d0f93cb57440))
* miscellaneous bug fixes ([df4be0f](https://github.com/garethgeorge/backrest/commit/df4be0f7bc014a3862f14fcf79cffc53f45c6ea0))
* prompt for user action to set an instance ID on upgrade ([294864f](https://github.com/garethgeorge/backrest/commit/294864fe433302571ba9ff9eb7c2dd475fa1c560))
* rebase stats panel onto a better chart library ([b22028e](https://github.com/garethgeorge/backrest/commit/b22028eb4f185be96ff4407fccafa2d1cdf491a1))
* reserve IDs starting and ending with '__' for internal use ([711064f](https://github.com/garethgeorge/backrest/commit/711064fb0017830bc148643617ca8da5aa0add41))
* retention policy display may show default values for some fields ([9d6c1ba](https://github.com/garethgeorge/backrest/commit/9d6c1baf87c31b7a2cfb633fdd228d58021f7b0f))
* run stats after every prune operation ([7fce593](https://github.com/garethgeorge/backrest/commit/7fce59311d531cb9058965cde780f8930cd98a9b))
* schedule view bug ([0764804](https://github.com/garethgeorge/backrest/commit/0764804ea558df6edd5e65ca1ea9c843a75fc147))
* secure download URLs when downloading tar archive of exported files ([a30d5ef](https://github.com/garethgeorge/backrest/commit/a30d5efe1c354dd6f6c91d3b1465a244077e1e47))
* UI fixes for restore row and settings modal ([e9d6cbe](https://github.com/garethgeorge/backrest/commit/e9d6cbeaff03675928e036461a999cb4bde64e54))
* use int64 for large values in structs for compatibility with 32bit devices ([#250](https://github.com/garethgeorge/backrest/issues/250)) ([84b4b68](https://github.com/garethgeorge/backrest/commit/84b4b68760ded53d9bda2fbc992646f309094f52))
* use locale to properly format time ([89a49c1](https://github.com/garethgeorge/backrest/commit/89a49c1fa7c6cafedef30bdf695e76920e2c690c))

## [0.17.2](https://github.com/garethgeorge/backrest/compare/v0.17.1...v0.17.2) (2024-04-18)

### Bug Fixes

- add tini to docker images to reap rclone processes left behind by restic ([6408518](https://github.com/garethgeorge/backrest/commit/6408518582fb2a1b529f5c9fb0c595df230f3df6))
- armv7 support for docker releases ([ec39533](https://github.com/garethgeorge/backrest/commit/ec39533e4cddf2f0354ec3fcb4c52ba37a9b00ec))
- bug in new task queue implementation ([5d6074e](https://github.com/garethgeorge/backrest/commit/5d6074eb296e6737f1959fba913c67e09e60ef47))
- improve restic pkg's output handling and buffering ([aacdf9b](https://github.com/garethgeorge/backrest/commit/aacdf9b7cd529a6f677cd7f1d9ed2fbbcadc9b8a))
- Linux ./install.sh script fails when used for updating backrest ([#226](https://github.com/garethgeorge/backrest/issues/226)) ([be09303](https://github.com/garethgeorge/backrest/commit/be0930368b83ba8f159b28bc286300c56bd6a3a3))
- use new orchestrator queue ([4a81889](https://github.com/garethgeorge/backrest/commit/4a81889d810d409ed42fcf07a0fa6a4ac97db72b))

## [0.17.1](https://github.com/garethgeorge/backrest/compare/v0.17.0...v0.17.1) (2024-04-12)

### Bug Fixes

- revert orchestrator changes ([07cffcb](https://github.com/garethgeorge/backrest/commit/07cffcb5d8dc018631fcd0d1f98cc01553a6574e))

## [0.17.0](https://github.com/garethgeorge/backrest/compare/v0.16.0...v0.17.0) (2024-04-12)

### Features

- add a Bash script to help Linux user manage Backrest ([#187](https://github.com/garethgeorge/backrest/issues/187)) ([d78bcfa](https://github.com/garethgeorge/backrest/commit/d78bcfab845a86523868a91fe200b2a3c4c07e07))
- allow hook exit codes to control backup execution (e.g fail, skip, etc) ([c4ae5b3](https://github.com/garethgeorge/backrest/commit/c4ae5b3f2257d6c04ed08188cfc509023137b460))
- release backrest as a homebrew tap ([16a7d0e](https://github.com/garethgeorge/backrest/commit/16a7d0e95ae51c9f86e2d38e2c494b324245a9db))
- use amd64 restic for arm64 Windows ([#201](https://github.com/garethgeorge/backrest/issues/201)) ([3770966](https://github.com/garethgeorge/backrest/commit/3770966111f096c84b4702e6639397e8efab93a7))
- use new task queue implementation in orchestrator ([1d04898](https://github.com/garethgeorge/backrest/commit/1d0489847e6fee5baed807117379738aceca4a2d))

### Bug Fixes

- address minor data race in command output handling and enable --race in coverage ([3223138](https://github.com/garethgeorge/backrest/commit/32231385ed20c0dccda12361eaac7cc088ec15a0))
- bugs in refactored task queue and improved coverage ([834b74f](https://github.com/garethgeorge/backrest/commit/834b74f0f3eec42055d1af6ecfe34d448f71d97b))
- cannot set retention policy buckets to 0 ([7e9bf15](https://github.com/garethgeorge/backrest/commit/7e9bf15976006c7f3ff96948d2b2c291737c9e88))
- **css:** fixing overflow issue ([#191](https://github.com/garethgeorge/backrest/issues/191)) ([1d9e43e](https://github.com/garethgeorge/backrest/commit/1d9e43e49b21adc4ed8ce1ec96199084981d709a))
- default BACKREST_PORT to 127.0.0.1:9898 (localhost only) when using install.sh ([eb07230](https://github.com/garethgeorge/backrest/commit/eb07230cc0843643406fa44ca21c3a138baced77))
- handle backpressure correctly in event stream ([4e2bf1f](https://github.com/garethgeorge/backrest/commit/4e2bf1f76c4d35d61fc48111baaa33b7b7a8c133))
- improve tooltips on AddRepoModal ([e2be189](https://github.com/garethgeorge/backrest/commit/e2be189f9e4bb617a69e4b9c15da3d1920549349))
- include ioutil helpers ([88a926b](https://github.com/garethgeorge/backrest/commit/88a926b0a3a52efb82da5df3423a001ed140639c))
- limit cmd log length to 32KB per operation ([92d52be](https://github.com/garethgeorge/backrest/commit/92d52bed8e84d6cd8dd331a1fa52a6e2d30cb7a7))
- misc UI and backend bug fixes ([e96f403](https://github.com/garethgeorge/backrest/commit/e96f4036df6849650d6e378c9a175fef86b2962b))
- refactor priority ordered task queue implementation ([8b9280e](https://github.com/garethgeorge/backrest/commit/8b9280ed57b84b7da814e285542c57b7c14209ae))
- spawn goroutine to update oplog with progress during backup/restore ([eab1c1b](https://github.com/garethgeorge/backrest/commit/eab1c1bffe2a1aec6afa9e054278ff98ca3047cf))
- use C:\Program Files\backrest on both x64 and 32-bit ([#200](https://github.com/garethgeorge/backrest/issues/200)) ([7b0d3aa](https://github.com/garethgeorge/backrest/commit/7b0d3aa1be7bc93363b00154d09502b4e4e63ba5))

## [0.16.0](https://github.com/garethgeorge/backrest/compare/v0.15.1...v0.16.0) (2024-03-30)

### Features

- allow disabling authentication ([8429174](https://github.com/garethgeorge/backrest/commit/84291746af5fc863f90bcf7ae9ba5a2d3ca26cdd))
- improve consistency of restic command execution and output capture ([16e22aa](https://github.com/garethgeorge/backrest/commit/16e22aa623c5a0a6e6b0e6df12a8e3d09c2ff31f))
- improve observability by exposing restic command logs in UI ([eeb8c8e](https://github.com/garethgeorge/backrest/commit/eeb8c8e6b377f96c0c39bd2b169b86986933d570))
- make hostname configurable in settings panel ([2e4e3cf](https://github.com/garethgeorge/backrest/commit/2e4e3cf9c78cac587a3a40635ec068726b3f4d2d))
- sort lists in configuration ([6f330ac](https://github.com/garethgeorge/backrest/commit/6f330ac37b8ce621fbe82594c41d6f5091f03dfd))
- support shoutrrr notification service ([fa6407c](https://github.com/garethgeorge/backrest/commit/fa6407cac25ed8f0a32cc9ed5fdd8454bc9abbe5))
- switch alpine as the default base image for docker releases ([7425c9b](https://github.com/garethgeorge/backrest/commit/7425c9bb0e08cf650e596ae43a736507313e3f2f))
- update macos install script to set PATH env var for use with rclone ([8cf43f2](https://github.com/garethgeorge/backrest/commit/8cf43f28921ef7182f1c655fa82470e74698d3ce))

### Bug Fixes

- add new logs to orchestrator and increase clock change polling to every 5 minutes ([5b7e2b0](https://github.com/garethgeorge/backrest/commit/5b7e2b080d31a2f77a5f9b6737dfbb84cfb63cce))
- api path relative to UI serving location to support reverse proxies with prefix stripping ([ac7f24e](https://github.com/garethgeorge/backrest/commit/ac7f24ed04679ed6cc3ea779325c0e0b49c9f526))
- cleanup spacing and hook titles in AddRepoModal and AddPlanModal ([c32874c](https://github.com/garethgeorge/backrest/commit/c32874c1d6fc8292a2fb91f0b22c7146083bc468))
- correctly auto-expand first 5 backups when opening plan/repo ([d7ca35b](https://github.com/garethgeorge/backrest/commit/d7ca35b66f61c12360905e98b775e3256210176e))
- include error messages in restic logs ([b68f7c6](https://github.com/garethgeorge/backrest/commit/b68f7c69138d516f84f9fca3040003604bff24e6))
- include restic binary in alpine and scratch docker images ([f7bd9f7](https://github.com/garethgeorge/backrest/commit/f7bd9f7d0a9c62baedd1a341eb76e836fb00cfa5))
- incorrectly indicate AM/PM in formatted date strings ([5d34e0b](https://github.com/garethgeorge/backrest/commit/5d34e0bfb5cffd44d971b0e1052574fe640049e7))
- make notification title optional on discord notifications ([e8bbe2c](https://github.com/garethgeorge/backrest/commit/e8bbe2c8f509de67181750f8451fae841b3fa195))
- make tree view the default panel for repo overview ([3f9c9f4](https://github.com/garethgeorge/backrest/commit/3f9c9f4ff8bea0f79b03222609d7c302e241bab2))
- tasks duplicated when config is updated during a running operation ([035684c](https://github.com/garethgeorge/backrest/commit/035684ca343b47dfb3f131c89e15f06e8155f550))

## [0.15.1](https://github.com/garethgeorge/backrest/compare/v0.15.0...v0.15.1) (2024-03-19)

### Bug Fixes

- forget operations failing with new retention policy format ([0a059bb](https://github.com/garethgeorge/backrest/commit/0a059bbb39ea6d5f6f989cc4a4541ec8aedbc071))

## [0.15.0](https://github.com/garethgeorge/backrest/compare/v0.13.0...v0.15.0) (2024-03-19)

### Features

- add 'compute stats' button to refresh stats on repo view ([1f42b6a](https://github.com/garethgeorge/backrest/commit/1f42b6ab4e0313bbb12e6bc22b561d7544504644))
- add option to disable scheduled execution of a plan ([aea74c5](https://github.com/garethgeorge/backrest/commit/aea74c51c0fb3908ece57f813c9ae6190e1fd46b))
- add release artifacts for arm32 ([a737371](https://github.com/garethgeorge/backrest/commit/a737371ed559f5b65e734b0d97c44dcb2749ce53))
- automatically remove Apples quarantine flag ([#155](https://github.com/garethgeorge/backrest/issues/155)) ([3e76beb](https://github.com/garethgeorge/backrest/commit/3e76bebd054eb7bfc9f8da4681459b863ae50c55))
- check for basic auth ([#110](https://github.com/garethgeorge/backrest/issues/110)) ([#129](https://github.com/garethgeorge/backrest/issues/129)) ([871c54f](https://github.com/garethgeorge/backrest/commit/871c54f35f8651632714ca7d3a3ab0e809549b51))
- improved stats visualization with graphs and cleanup operation filtering ([5b362cc](https://github.com/garethgeorge/backrest/commit/5b362ccbb45e59954dad574b93848195d45b55ef))
- pass through all env variables from parent process to restic ([24afd51](https://github.com/garethgeorge/backrest/commit/24afd514ad80f542e6e1862d1c42195c6fbe1b47))
- support flag overrides for 'restic backup' in plan configuration ([56f5e40](https://github.com/garethgeorge/backrest/commit/56f5e405037a6309a3d1299356b363cd84281aef))
- use disambiguated retention policy format ([5a5a229](https://github.com/garethgeorge/backrest/commit/5a5a229f456bf3d4d34cb4751c2a2ff3b6907511))

### Bug Fixes

- alpine linux Dockerfile and add openssh ([3cb9d27](https://github.com/garethgeorge/backrest/commit/3cb9d2717c1bda7bb7ed4e029ac938c851b9f664))
- backrest shows hidden operations in list view ([c013f06](https://github.com/garethgeorge/backrest/commit/c013f069ff5eab6177d2bde373f23efe34b1aa8d))
- BackupInfoCollector handling of filtered events ([f1e4619](https://github.com/garethgeorge/backrest/commit/f1e4619e9d98416289fb0ee51d56ff48e163b85d))
- bugs in env var validation and form field handling ([7e909c4](https://github.com/garethgeorge/backrest/commit/7e909c4a96b053e8093f3b4f3d26c46b1c618947))
- compression progress ratio should be float64 ([1759b5d](https://github.com/garethgeorge/backrest/commit/1759b5dc55ab17a1c76d47adee7f4e21f7ef09f5))
- handle timezone correctly with tzdata package on alpine ([0e94f30](https://github.com/garethgeorge/backrest/commit/0e94f308cde40059f9c4104ed21f8c701a349c57))
- install rclone with apk for alpine image ([#138](https://github.com/garethgeorge/backrest/issues/138)) ([79715a9](https://github.com/garethgeorge/backrest/commit/79715a97b34af60ca90894065d89c9ae603f0a59))
- proper display of retention policy ([38ff5fe](https://github.com/garethgeorge/backrest/commit/38ff5fecee3ff3cdff5c7ccecb48e600eb714511))
- properly parse repo flags ([348ec46](https://github.com/garethgeorge/backrest/commit/348ec4690cab74c3089f2be33d889df3002a5a97))
- stat operation interval for long running repos ([f2477ab](https://github.com/garethgeorge/backrest/commit/f2477ab06cbe571723cd7290e06e8890747f81aa))
- stats chart titles invisible on light color theme ([746fd9c](https://github.com/garethgeorge/backrest/commit/746fd9cf768f0c87a25f0015bd20289716b08604))

### Miscellaneous Chores

- bump version to 0.15.0 ([db4b76d](https://github.com/garethgeorge/backrest/commit/db4b76de8ed09c9eda6216e8dfe041518f5bbfc5))

## [0.13.0](https://github.com/garethgeorge/backrest/compare/v0.12.2...v0.13.0) (2024-02-21)

### Features

- add case insensitive excludes (iexcludes) ([#108](https://github.com/garethgeorge/backrest/issues/108)) ([bf6fb7e](https://github.com/garethgeorge/backrest/commit/bf6fb7e71402590961271e91ad6da63db27ff5ad))
- add flags to configure backrest options e.g. --config-file, --data-dir, --restic-cmd, --bind-address ([41ddc8e](https://github.com/garethgeorge/backrest/commit/41ddc8e1a9d5501a92498c8cf3c72625bd181f8a))
- add opt-in auto-unlock feature to remove locks on forget and prune ([#107](https://github.com/garethgeorge/backrest/issues/107)) ([c1ee33f](https://github.com/garethgeorge/backrest/commit/c1ee33f0cd65a23ec0090852ee0fc5fa50e72b64))
- add rclone binary to docker image and arm64 support ([#105](https://github.com/garethgeorge/backrest/issues/105)) ([5a49f2f](https://github.com/garethgeorge/backrest/commit/5a49f2f063e887cba85bba0347ebce3efe15753e))
- bundle rclone, busybox commands, and bash in default backrest docker image ([cec04f8](https://github.com/garethgeorge/backrest/commit/cec04f8f745d4bcfd49829c43367c61cb9778174))
- display non-fatal errors in backup operations (e.g. unreadable files) in UI ([#100](https://github.com/garethgeorge/backrest/issues/100)) ([caac35a](https://github.com/garethgeorge/backrest/commit/caac35a5402d056b626b59d19084d6a699d4346d))

### Bug Fixes

- improve error message when rclone config is missing ([663b430](https://github.com/garethgeorge/backrest/commit/663b430598e0890df74989af12ae81fae7922251))
- improved sidebar status refresh interval during live operations ([3d192fd](https://github.com/garethgeorge/backrest/commit/3d192fd59d98c242ed583d00eeec37e68a4a2ff5))
- live backup progress updates with partial-backup errors ([97a4948](https://github.com/garethgeorge/backrest/commit/97a494847ac5031866c31db0bb32219e6b2a0038))
- migrate prune policy options to oneof ([ef41d34](https://github.com/garethgeorge/backrest/commit/ef41d34d5312b6a3bcc4af536f64275cd20da657))
- restore operations should succeed for unassociated snapshots ([448107d](https://github.com/garethgeorge/backrest/commit/448107d22612f040fd45493246088277a4a72f63))
- separate docker images for scratch and alpine linux base ([#106](https://github.com/garethgeorge/backrest/issues/106)) ([40e3e04](https://github.com/garethgeorge/backrest/commit/40e3e04a686f0a1749fa39e15821e6310e0ccf52))

## [0.12.2](https://github.com/garethgeorge/backrest/compare/v0.12.1...v0.12.2) (2024-02-16)

### Bug Fixes

- release-please automation ([63ddf15](https://github.com/garethgeorge/backrest/commit/63ddf15bf9799de30bda8548421e11e1bcd9ed05))

## [0.12.1](https://github.com/garethgeorge/backrest/compare/v0.12.0...v0.12.1) (2024-02-16)

### Bug Fixes

- delete event button in UI is hard to see on light theme ([8a05df8](https://github.com/garethgeorge/backrest/commit/8a05df87fcc44699c890f0cbe1065d79f49e1cc2))
- use 'embed' to package WebUI sources instead of go.rice ([e3ba5cf](https://github.com/garethgeorge/backrest/commit/e3ba5cf12ebfedafaa2125687bd7522f29ccab51))

## [0.12.0](https://github.com/garethgeorge/backrest/compare/v0.11.1...v0.12.0) (2024-02-15)

### Features

- add button to forget individual snapshots ([276b1d2](https://github.com/garethgeorge/backrest/commit/276b1d2c602ad0f787958452070771af3e69f073))
- add slack webhook ([8fa90ab](https://github.com/garethgeorge/backrest/commit/8fa90ab9ca48f0888ed0a5d263cb697758063188))
- Add support for multiple sets of expected env vars per repo scheme ([#90](https://github.com/garethgeorge/backrest/issues/90)) ([da0551c](https://github.com/garethgeorge/backrest/commit/da0551c19a98fe675d278e34f8e3cc58ac9edaf5))
- clear operations from history ([dc7a3a5](https://github.com/garethgeorge/backrest/commit/dc7a3a59a2400f97dd6b8140c6e70a34105496f9))
- Windows WebUI uses correct path separator ([f5521e7](https://github.com/garethgeorge/backrest/commit/f5521e7b56e446fa2062a95560f315621b77d3e6))

### Bug Fixes

- cleanup old versions of restic when upgrading ([79f529f](https://github.com/garethgeorge/backrest/commit/79f529f8edfb9bf893e74f7b1355bd7f2d7bdc3f))
- hide delete operation button if operation is in progress or pending ([08c8762](https://github.com/garethgeorge/backrest/commit/08c876243febb99a68740c449055e850f37d740e))
- retention policy configuration in add plan view ([dd24d90](https://github.com/garethgeorge/backrest/commit/dd24d9024f5ade62535956b1449dae75627ce493))
- stats operations running at wrong interval ([05e5ae0](https://github.com/garethgeorge/backrest/commit/05e5ae0c455680bf9fbc9b4b2a9fbf96bcfdfc3b))

## [0.11.1](https://github.com/garethgeorge/backrest/compare/v0.11.0...v0.11.1) (2024-02-08)

### Bug Fixes

- backrest fails to create directory for jwt secrets ([0067edf](https://github.com/garethgeorge/backrest/commit/0067edf378b01147f0041c225994098cb9c452ab))
- form bugs in UI e.g. awkward behavior when modifying hooks ([4fcf526](https://github.com/garethgeorge/backrest/commit/4fcf52602c114e2c639fc4302a9b8e8d51180a4d))
- update restic version to 1.16.4 ([668a7cb](https://github.com/garethgeorge/backrest/commit/668a7cb5bb5c0955a0e3186b2dd9329cedddd96f))
- wrong field names in hooks form ([3540904](https://github.com/garethgeorge/backrest/commit/354090497b73d40d8a9e705d1aa0c4662ffc4b0e))
- wrong value passed to --max-unused when providing a custom prune policy ([34175f2](https://github.com/garethgeorge/backrest/commit/34175f273630f7d2324a4d6b5f9f2f7576dd6608))

## [0.11.0](https://github.com/garethgeorge/backrest/compare/v0.10.1...v0.11.0) (2024-02-04)

### Features

- add user configurable command hooks for backup lifecycle events ([#60](https://github.com/garethgeorge/backrest/issues/60)) ([9be413b](https://github.com/garethgeorge/backrest/commit/9be413bbcca796862f161a769991ab695a50b464))
- authentication for WebUI ([#62](https://github.com/garethgeorge/backrest/issues/62)) ([4a1f326](https://github.com/garethgeorge/backrest/commit/4a1f3268a7de0533e0a979b9e97a7117b028358e))
- implement discord hook type ([25924b6](https://github.com/garethgeorge/backrest/commit/25924b6197c870f9dfc1e04f5be39377251e7f2d))
- implement gotify hook type ([e0ce655](https://github.com/garethgeorge/backrest/commit/e0ce6558c047f3aff068ee5d475fa1bdba380c4d))
- support keep-all retention policy for append-only backups ([f163c02](https://github.com/garethgeorge/backrest/commit/f163c02d7d2c798b4057037a996de44e34de9f2b))

### Bug Fixes

- add API test coverage and fix minor bugs ([f5bb74b](https://github.com/garethgeorge/backrest/commit/f5bb74bf246fcd5712dbbc85f4233169f7db4aa7))
- add first time setup hint for user authentication ([4a565f2](https://github.com/garethgeorge/backrest/commit/4a565f2cdcd091e0eabc302ab91e53012f53eb26))
- add test coverage for log rotation ([f1084ca](https://github.com/garethgeorge/backrest/commit/f1084cab4894751ba4a92f9be6b6b70d9084d0e6))
- bugfixes for auth flow ([427792c](https://github.com/garethgeorge/backrest/commit/427792c7244fb712bbea0557d4a6c7ee07052534))
- stats not displaying on long running repos ([f1ba1d9](https://github.com/garethgeorge/backrest/commit/f1ba1d91f37234f24ae5202d27114a33432366da))
- store large log outputs in tar bundles of logs ([0cf01e0](https://github.com/garethgeorge/backrest/commit/0cf01e020640b0145bcd0d25a38cde1fce940aff))
- windows install errors on decompressing zip archive ([5323b9f](https://github.com/garethgeorge/backrest/commit/5323b9ffc065bc3b28171575cdccc4358b69750b))

## [0.10.1](https://github.com/garethgeorge/backrest/compare/v0.10.0...v0.10.1) (2024-01-25)

### Bug Fixes

- chmod config 0600 such that only the creating user can read ([ecff0e5](https://github.com/garethgeorge/backrest/commit/ecff0e57c1fa4d65f35774d227a27222af8e7921))
- install scripts handle working dir correctly ([dcff2ad](https://github.com/garethgeorge/backrest/commit/dcff2adf60222030043d7a227d27e74f555ab376))
- relax name regex for plans and repos ([ee6134a](https://github.com/garethgeorge/backrest/commit/ee6134af76c3e90f542f67b89b2571f060db5590))
- sftp support using public key authentication ([bedb302](https://github.com/garethgeorge/backrest/commit/bedb302a025438a58309f26b046c9b6d49316414))
- typos in validation error messages in addrepomodel ([3b79afb](https://github.com/garethgeorge/backrest/commit/3b79afb2b18530deaa10cca08a60941a64c6fd9b))

## [0.10.0](https://github.com/garethgeorge/backrest/compare/v0.9.3...v0.10.0) (2024-01-15)

### Features

- make prune policy configurable in the addrepoview in the UI ([3fd08eb](https://github.com/garethgeorge/backrest/commit/3fd08eb8e4b455db656a0680318851824fdad2db))
- update restic dependency to v0.16.3 ([ac8db31](https://github.com/garethgeorge/backrest/commit/ac8db31713d4db3c2240b7f7c006e518e9e0726c))
- verify gpg signature when downloading and installing restic binary ([04106d1](https://github.com/garethgeorge/backrest/commit/04106d15d5ad73db6e670e84340ac1f9be200a23))

## [0.9.3](https://github.com/garethgeorge/backrest/compare/v0.9.2...v0.9.3) (2024-01-05)

### Bug Fixes

- correctly mark tasks as inprogress before execution ([b19438a](https://github.com/garethgeorge/backrest/commit/b19438afbd7b83dc964774347e64491143a3a5d2))
- correctly select light/dark mode based on system colortheme ([b64199c](https://github.com/garethgeorge/backrest/commit/b64199c140db7d2a77b58219cee088d22ec81954))

## [0.9.2](https://github.com/garethgeorge/backrest/compare/v0.9.1...v0.9.2) (2024-01-01)

### Bug Fixes

- possible race condition in scheduled task heap ([30874c9](https://github.com/garethgeorge/backrest/commit/30874c9150f32a0fba5f1ea99bc77bcc978d8b03))

## [0.9.1](https://github.com/garethgeorge/backrest/compare/v0.9.0...v0.9.1) (2024-01-01)

### Bug Fixes

- failed forget operations are hidden in the UI ([9896446](https://github.com/garethgeorge/backrest/commit/9896446ccfbcb8475a21b5fb565ebb73cb6bac2c))
- UI buttons spin while waiting for tasks to complete ([c767fa7](https://github.com/garethgeorge/backrest/commit/c767fa7476d76f1b4eb49443a19ee1cedb4eb70a))

## [0.9.0](https://github.com/garethgeorge/backrest/compare/v0.8.1...v0.9.0) (2023-12-31)

### Features

- add backrest logo ([5add0d8](https://github.com/garethgeorge/backrest/commit/5add0d8ffa829a71103520c94eacae17966f2a9f))
- add mobile layout ([9c7f227](https://github.com/garethgeorge/backrest/commit/9c7f227ad0f5df34d66390c94b64e9f5181d24f0))
- index snapshots created outside of backrest ([7711297](https://github.com/garethgeorge/backrest/commit/7711297a84170a733c5ccdb3e89617efc878cf69))
- schedule index operations and stats refresh from repo view ([851bd12](https://github.com/garethgeorge/backrest/commit/851bd125b640e65a5b98b67d28d2f29e94411646))

### Bug Fixes

- operations associated with incorrect ID when tasks are rescheduled ([25871c9](https://github.com/garethgeorge/backrest/commit/25871c99920d8717e91bf1a921109b9df82a59a1))
- reduce stats refresh frequency ([adbe005](https://github.com/garethgeorge/backrest/commit/adbe0056d82a5d9f890ce79b1120f5084bdc7124))
- stat never runs ([3f3252d](https://github.com/garethgeorge/backrest/commit/3f3252d47951270fbf5f21b0831effb121d3ba3f))
- stats task priority ([6bfe769](https://github.com/garethgeorge/backrest/commit/6bfe769fe037a5f2d35947574a5ed7e26ba981a8))
- tasks run late when laptops resume from sleep ([cb78298](https://github.com/garethgeorge/backrest/commit/cb78298cffb492560717d5f8bdcd5941f7976f2e))
- UI and code quality improvements ([c5e435d](https://github.com/garethgeorge/backrest/commit/c5e435d640bc8e79ceacf7f64d4cf75644859204))

## [0.8.0](https://github.com/garethgeorge/backrest/compare/v0.7.0...v0.8.0) (2023-12-25)

### Features

- add repo stats to restic package ([26d4724](https://github.com/garethgeorge/backrest/commit/26d47243c1e31f17c4d8adc6227325551854ce1f))
- add stats to repo view e.g. total size in storage ([adb0e3f](https://github.com/garethgeorge/backrest/commit/adb0e3f23050a86cd1c507d374e9d45f5eb5ee27))
- display last operation status for each plan and repo in UI ([cc11197](https://github.com/garethgeorge/backrest/commit/cc111970ca2e61cf39804378808aa5b5f77f9581))

### Bug Fixes

- crashing bug on partial backup ([#39](https://github.com/garethgeorge/backrest/issues/39)) ([fba6c8d](https://github.com/garethgeorge/backrest/commit/fba6c8da869d66b7b44f87a0dc1e3779924c31b7))
- install scripts and improved asset compression ([b8c2e81](https://github.com/garethgeorge/backrest/commit/b8c2e813586f2b48c78d70e09a29c5052621caf1))

## [0.7.0](https://github.com/garethgeorge/backrest/compare/v0.6.0...v0.7.0) (2023-12-22)

### Features

- add activity bar to UI heading ([f5c3e76](https://github.com/garethgeorge/backrest/commit/f5c3e762ed4ed3c908e843d74985fb6c7b253db7))
- add clear error history button ([48d80b9](https://github.com/garethgeorge/backrest/commit/48d80b9473db6619518924d0849b0eda78e62afa))
- add repo view ([9522ac1](https://github.com/garethgeorge/backrest/commit/9522ac18deedc15311d3d464ee36c20e7f72e39f))
- autoinstall required restic version ([b385c01](https://github.com/garethgeorge/backrest/commit/b385c011210087e6d6992a4e4b279fec4b22ab89))
- basic forget support in backend and UI ([d22d9d1](https://github.com/garethgeorge/backrest/commit/d22d9d1a05831fae94ce397c0c73c6292d378cf5))
- begin UI integration with backend ([cccdd29](https://github.com/garethgeorge/backrest/commit/cccdd297c15cd47268b2a1903e9624bdbca3dc68))
- display queued operations ([0c818bb](https://github.com/garethgeorge/backrest/commit/0c818bb9452a944d8b1127e553142e1e60ed90af))
- forget soft-deletes operations associated with removed snapshots ([f3dc7ff](https://github.com/garethgeorge/backrest/commit/f3dc7ffd077fef67870852f8f4e8b9aa6c94806e))
- forget soft-deletes operations associated with removed snapshots ([38bc107](https://github.com/garethgeorge/backrest/commit/38bc107db394716e34245f1edefc5e4cf4a15333))
- implement add plan UI ([9288589](https://github.com/garethgeorge/backrest/commit/92885898cf551a2dcb4bb315f130138cd7a8cc67))
- implement backup scheduling in orchestrator ([eadb1a8](https://github.com/garethgeorge/backrest/commit/eadb1a82019f0cfc82edf8559adbad7730a4e86a))
- implement basic plan view ([4c6f042](https://github.com/garethgeorge/backrest/commit/4c6f042250946a036e46225e669ee39e2433b198))
- implement delete button for plan and repo UIs ([ffb0d85](https://github.com/garethgeorge/backrest/commit/ffb0d859f19f4af66a7521768dab083995f9672a))
- implement forget and prune support in restic pkg ([ffb4573](https://github.com/garethgeorge/backrest/commit/ffb4573737a73cc32f325bc0b9c3feed764b7879))
- implement forget operation ([ebccf3b](https://github.com/garethgeorge/backrest/commit/ebccf3bc3b78083aee635de7c6ae23b52ee88284))
- implement garbage collection of old operations ([46456a8](https://github.com/garethgeorge/backrest/commit/46456a88870934506ede4b67c3dfaa2f2afcee14))
- implement prune support ([#25](https://github.com/garethgeorge/backrest/issues/25)) ([a311b0a](https://github.com/garethgeorge/backrest/commit/a311b0a3fb5315f17d66361a3e72fa10b8a744a1))
- implement repo unlocking and operation list implementation ([6665ad9](https://github.com/garethgeorge/backrest/commit/6665ad98d7f54bea30ea532932a8a3409717c913))
- implement repo, edit, and supporting RPCs ([d282c32](https://github.com/garethgeorge/backrest/commit/d282c32c8bd3d8f5747e934d4af6a84faca1ec86))
- implement restore operation through snapshot browser UI ([#27](https://github.com/garethgeorge/backrest/issues/27)) ([d758509](https://github.com/garethgeorge/backrest/commit/d758509797e21e3ec4bc67eff4d974604e4a5476))
- implement snapshot browsing ([8ffffa0](https://github.com/garethgeorge/backrest/commit/8ffffa05e41ca31e2d38fde5427dae34ac4a1abb))
- implement snapshot indexing ([a90b30e](https://github.com/garethgeorge/backrest/commit/a90b30e19f7107874bbfe244451b07f72c437213))
- improve oplist performance and display forget operations in oplist ([#22](https://github.com/garethgeorge/backrest/issues/22)) ([51b4921](https://github.com/garethgeorge/backrest/commit/51b49214e3d32cc4b28e13085bd196ba164a8c19))
- initial oplog implementation ([dd9142c](https://github.com/garethgeorge/backrest/commit/dd9142c0e97e1175ff12f2861220af0e0d68b7d9))
- initial optree implementation ([ba390a2](https://github.com/garethgeorge/backrest/commit/ba390a2ca1b5e9adaab36a7db0d988f54f5a6cdd))
- initial Windows OS support ([f048cbf](https://github.com/garethgeorge/backrest/commit/f048cbf10dc60da51cd7f5aee4614a8750fd85b2))
- match system color theme (darkmode support) ([a8762dc](https://github.com/garethgeorge/backrest/commit/a8762dca329927b93db40b01cc011c00e12891f0))
- operations IDs are ordered by operation timestamp ([a1ed6f9](https://github.com/garethgeorge/backrest/commit/a1ed6f90ba1d608e00c53221db45b67251085aa7))
- present list of operations on plan view ([6491dbe](https://github.com/garethgeorge/backrest/commit/6491dbed146967c0e12eee4392d1d12843dc7c5e))
- repo can be created through UI ([9ccade5](https://github.com/garethgeorge/backrest/commit/9ccade5ccd97f4e485d52ad5c675be6b0a4a1049))
- scaffolding basic UI structure ([1273f81](https://github.com/garethgeorge/backrest/commit/1273f8105a2549b0ccd0c7a588eb60646b66366e))
- show snapshots in sidenav ([1a9a5b6](https://github.com/garethgeorge/backrest/commit/1a9a5b60d24dd75752e5a3f84dd87af3e38422bb))
- snapshot items are viewable in the UI and minor element ordering fixes ([a333001](https://github.com/garethgeorge/backrest/commit/a33300175c645f31b95b3038de02821a1f3d5559))
- support ImportSnapshotOperation in oplog ([89f95b3](https://github.com/garethgeorge/backrest/commit/89f95b351fe250534cd39ac27ff34b2b148256e1))
- support task cancellation ([fc9c06d](https://github.com/garethgeorge/backrest/commit/fc9c06df00409b73dda23f4be031746f492b1a24))
- update getting started guide ([2c421d6](https://github.com/garethgeorge/backrest/commit/2c421d661501fa4a3120aa3f39937cd58b29c2dc))

### Bug Fixes

- backup ordering in tree view ([b9c8b3e](https://github.com/garethgeorge/backrest/commit/b9c8b3e378e88a0feff4d477d9d97eb5db075382))
- build and test fixes ([4957496](https://github.com/garethgeorge/backrest/commit/49574967871494dcb5095e5699610097466f57f9))
- connectivity issues with embedded server ([482cc8e](https://github.com/garethgeorge/backrest/commit/482cc8ebbc93b919991f6566b212247c5874f70f))
- deadlock in snapshots ([93b2120](https://github.com/garethgeorge/backrest/commit/93b2120f74ea348e5084ab430573368bf4066eec))
- forget deadlocking and misc smaller bugs ([b7c633d](https://github.com/garethgeorge/backrest/commit/b7c633d021d68d4880a5f442ce70a858002b4af2))
- hide no-op prune operations ([20dd78c](https://github.com/garethgeorge/backrest/commit/20dd78cac4bdd6385cb7a0ea9ff0be75fde9135b))
- improve error message formatting ([ae33b01](https://github.com/garethgeorge/backrest/commit/ae33b01de408af3b1d711a369298a2782a24ad1e))
- improve operation ordering to fix snapshots indexed before forget operation ([#21](https://github.com/garethgeorge/backrest/issues/21)) ([b513b08](https://github.com/garethgeorge/backrest/commit/b513b08e51434c28c90f5f062b4ae292f6854f4e))
- improve output detail collection for command failures ([c492f9b](https://github.com/garethgeorge/backrest/commit/c492f9ba63169942509349797ebe951879b53635))
- improve UI performance ([8488d46](https://github.com/garethgeorge/backrest/commit/8488d461bd7ffec2e8171d67f83093c32c79073f))
- improve Windows path handling ([426aad4](https://github.com/garethgeorge/backrest/commit/426aad4890d2de5d70cd2e0232c0d11c42606c92))
- incorrrect handling of oplog events in UI ([95ca96a](https://github.com/garethgeorge/backrest/commit/95ca96a31f2e1ead2702164ec8675e4b4f54cf1d))
- operation ordering in tree view ([2b4e1a2](https://github.com/garethgeorge/backrest/commit/2b4e1a2fdbf11b010ddbcd0b6fd2640d01e4dbc8))
- operations marked as 'warn' rather than 'error' for partial backups ([fe92b62](https://github.com/garethgeorge/backrest/commit/fe92b625780481193e0ab63fbbdddb889bbda2a8))
- ordering of operations when viewed from backup tree ([063f086](https://github.com/garethgeorge/backrest/commit/063f086a6e31df250dd9be42cdb5fa549307106f))
- race condition in snapshot browser ([f239b91](https://github.com/garethgeorge/backrest/commit/f239b9170415e063ec8d60a5b5e14ae3610b9bad))
- relax output parsing to skip over warnings ([8f85b74](https://github.com/garethgeorge/backrest/commit/8f85b747f57844bbc898668723eec50a1666aa39))
- repo orchestrator tests ([d077fc8](https://github.com/garethgeorge/backrest/commit/d077fc83c97b7fbdbeda9702828c8780182b2616))
- restic fails to detect summary event for very short backups ([46b2a85](https://github.com/garethgeorge/backrest/commit/46b2a8567706ddb21cfcf3e18b57e16d50809b56))
- restic should initialize repo on backup operation ([e57abbd](https://github.com/garethgeorge/backrest/commit/e57abbdcb1864c362e6ae3c22850c0380671cb34))
- restora should not init repos added manually e.g. without the UI ([68b50e1](https://github.com/garethgeorge/backrest/commit/68b50e1eb5a2ebd861c869f71f49d196cb5214f8))
- snapshots out of order in UI ([b9bcc7e](https://github.com/garethgeorge/backrest/commit/b9bcc7e7c758abafa4878b6ef895adf2d2d0bc42))
- standardize on fully qualified snapshot_id and decouple protobufs from restic package ([e6031bf](https://github.com/garethgeorge/backrest/commit/e6031bfa543a7300e622c1b0f56efc6320e7611e))
- support more versions of restic ([0cdfd11](https://github.com/garethgeorge/backrest/commit/0cdfd115e29a0b08d5814e71c0f4a8f2baf52e90))
- task cancellation ([d49b729](https://github.com/garethgeorge/backrest/commit/d49b72996ea7fd0543d55db3fc8e1127fe5a2476))
- task priority not taking effect ([af7462c](https://github.com/garethgeorge/backrest/commit/af7462cefb130153cdaaa08e8ebefefa40e80e49))
- time formatting in operation list ([53c7f12](https://github.com/garethgeorge/backrest/commit/53c7f1248f5284080fff872ac79b3996474412b3))
- UI layout adjustments ([7d1b95c](https://github.com/garethgeorge/backrest/commit/7d1b95c81f0f69840ce1d20cb0d4a4bb90011dc9))
- unexpected config location on MacOS ([8d40576](https://github.com/garethgeorge/backrest/commit/8d40576c6526d6f180c96fbeb81d7f59f56b51b8))
- use timezone offset when grouping operations in OperationTree ([06240bd](https://github.com/garethgeorge/backrest/commit/06240bd7adabd76424025030cfde2fb5e54c219f))

## [0.6.0](https://github.com/garethgeorge/backrest/compare/v0.5.0...v0.6.0) (2023-12-22)

### Features

- add activity bar to UI heading ([f5c3e76](https://github.com/garethgeorge/backrest/commit/f5c3e762ed4ed3c908e843d74985fb6c7b253db7))
- add clear error history button ([48d80b9](https://github.com/garethgeorge/backrest/commit/48d80b9473db6619518924d0849b0eda78e62afa))
- add repo view ([9522ac1](https://github.com/garethgeorge/backrest/commit/9522ac18deedc15311d3d464ee36c20e7f72e39f))
- implement garbage collection of old operations ([46456a8](https://github.com/garethgeorge/backrest/commit/46456a88870934506ede4b67c3dfaa2f2afcee14))
- support task cancellation ([fc9c06d](https://github.com/garethgeorge/backrest/commit/fc9c06df00409b73dda23f4be031746f492b1a24))

### Bug Fixes

- backup ordering in tree view ([b9c8b3e](https://github.com/garethgeorge/backrest/commit/b9c8b3e378e88a0feff4d477d9d97eb5db075382))
- hide no-op prune operations ([20dd78c](https://github.com/garethgeorge/backrest/commit/20dd78cac4bdd6385cb7a0ea9ff0be75fde9135b))
- incorrrect handling of oplog events in UI ([95ca96a](https://github.com/garethgeorge/backrest/commit/95ca96a31f2e1ead2702164ec8675e4b4f54cf1d))
- operation ordering in tree view ([2b4e1a2](https://github.com/garethgeorge/backrest/commit/2b4e1a2fdbf11b010ddbcd0b6fd2640d01e4dbc8))
- operations marked as 'warn' rather than 'error' for partial backups ([fe92b62](https://github.com/garethgeorge/backrest/commit/fe92b625780481193e0ab63fbbdddb889bbda2a8))
- race condition in snapshot browser ([f239b91](https://github.com/garethgeorge/backrest/commit/f239b9170415e063ec8d60a5b5e14ae3610b9bad))
- restic should initialize repo on backup operation ([e57abbd](https://github.com/garethgeorge/backrest/commit/e57abbdcb1864c362e6ae3c22850c0380671cb34))
- backrest should not init repos added manually e.g. without the UI ([68b50e1](https://github.com/garethgeorge/backrest/commit/68b50e1eb5a2ebd861c869f71f49d196cb5214f8))
- task cancellation ([d49b729](https://github.com/garethgeorge/backrest/commit/d49b72996ea7fd0543d55db3fc8e1127fe5a2476))
- use timezone offset when grouping operations in OperationTree ([06240bd](https://github.com/garethgeorge/backrest/commit/06240bd7adabd76424025030cfde2fb5e54c219f))

## [0.5.0](https://github.com/garethgeorge/backrest/compare/v0.4.0...v0.5.0) (2023-12-10)

### Features

- implement repo unlocking and operation list implementation ([6665ad9](https://github.com/garethgeorge/backrest/commit/6665ad98d7f54bea30ea532932a8a3409717c913))
- initial Windows OS support ([f048cbf](https://github.com/garethgeorge/backrest/commit/f048cbf10dc60da51cd7f5aee4614a8750fd85b2))
- match system color theme (darkmode support) ([a8762dc](https://github.com/garethgeorge/backrest/commit/a8762dca329927b93db40b01cc011c00e12891f0))

### Bug Fixes

- improve output detail collection for command failures ([c492f9b](https://github.com/garethgeorge/backrest/commit/c492f9ba63169942509349797ebe951879b53635))
- improve Windows path handling ([426aad4](https://github.com/garethgeorge/backrest/commit/426aad4890d2de5d70cd2e0232c0d11c42606c92))
- ordering of operations when viewed from backup tree ([063f086](https://github.com/garethgeorge/backrest/commit/063f086a6e31df250dd9be42cdb5fa549307106f))
- relax output parsing to skip over warnings ([8f85b74](https://github.com/garethgeorge/backrest/commit/8f85b747f57844bbc898668723eec50a1666aa39))
- snapshots out of order in UI ([b9bcc7e](https://github.com/garethgeorge/backrest/commit/b9bcc7e7c758abafa4878b6ef895adf2d2d0bc42))
- unexpected config location on MacOS ([8d40576](https://github.com/garethgeorge/backrest/commit/8d40576c6526d6f180c96fbeb81d7f59f56b51b8))

## [0.4.0](https://github.com/garethgeorge/backrest/compare/v0.3.0...v0.4.0) (2023-12-04)

### Features

- implement prune support ([#25](https://github.com/garethgeorge/backrest/issues/25)) ([a311b0a](https://github.com/garethgeorge/backrest/commit/a311b0a3fb5315f17d66361a3e72fa10b8a744a1))
- implement restore operation through snapshot browser UI ([#27](https://github.com/garethgeorge/backrest/issues/27)) ([d758509](https://github.com/garethgeorge/backrest/commit/d758509797e21e3ec4bc67eff4d974604e4a5476))

## [0.3.0](https://github.com/garethgeorge/backrest/compare/v0.2.0...v0.3.0) (2023-12-03)

### Features

- autoinstall required restic version ([b385c01](https://github.com/garethgeorge/backrest/commit/b385c011210087e6d6992a4e4b279fec4b22ab89))
- basic forget support in backend and UI ([d22d9d1](https://github.com/garethgeorge/backrest/commit/d22d9d1a05831fae94ce397c0c73c6292d378cf5))
- begin UI integration with backend ([cccdd29](https://github.com/garethgeorge/backrest/commit/cccdd297c15cd47268b2a1903e9624bdbca3dc68))
- display queued operations ([0c818bb](https://github.com/garethgeorge/backrest/commit/0c818bb9452a944d8b1127e553142e1e60ed90af))
- forget soft-deletes operations associated with removed snapshots ([f3dc7ff](https://github.com/garethgeorge/backrest/commit/f3dc7ffd077fef67870852f8f4e8b9aa6c94806e))
- forget soft-deletes operations associated with removed snapshots ([38bc107](https://github.com/garethgeorge/backrest/commit/38bc107db394716e34245f1edefc5e4cf4a15333))
- implement add plan UI ([9288589](https://github.com/garethgeorge/backrest/commit/92885898cf551a2dcb4bb315f130138cd7a8cc67))
- implement backup scheduling in orchestrator ([eadb1a8](https://github.com/garethgeorge/backrest/commit/eadb1a82019f0cfc82edf8559adbad7730a4e86a))
- implement basic plan view ([4c6f042](https://github.com/garethgeorge/backrest/commit/4c6f042250946a036e46225e669ee39e2433b198))
- implement delete button for plan and repo UIs ([ffb0d85](https://github.com/garethgeorge/backrest/commit/ffb0d859f19f4af66a7521768dab083995f9672a))
- implement forget and prune support in restic pkg ([ffb4573](https://github.com/garethgeorge/backrest/commit/ffb4573737a73cc32f325bc0b9c3feed764b7879))
- implement forget operation ([ebccf3b](https://github.com/garethgeorge/backrest/commit/ebccf3bc3b78083aee635de7c6ae23b52ee88284))
- implement repo, edit, and supporting RPCs ([d282c32](https://github.com/garethgeorge/backrest/commit/d282c32c8bd3d8f5747e934d4af6a84faca1ec86))
- implement snapshot browsing ([8ffffa0](https://github.com/garethgeorge/backrest/commit/8ffffa05e41ca31e2d38fde5427dae34ac4a1abb))
- implement snapshot indexing ([a90b30e](https://github.com/garethgeorge/backrest/commit/a90b30e19f7107874bbfe244451b07f72c437213))
- improve oplist performance and display forget operations in oplist ([#22](https://github.com/garethgeorge/backrest/issues/22)) ([51b4921](https://github.com/garethgeorge/backrest/commit/51b49214e3d32cc4b28e13085bd196ba164a8c19))
- initial oplog implementation ([dd9142c](https://github.com/garethgeorge/backrest/commit/dd9142c0e97e1175ff12f2861220af0e0d68b7d9))
- initial optree implementation ([ba390a2](https://github.com/garethgeorge/backrest/commit/ba390a2ca1b5e9adaab36a7db0d988f54f5a6cdd))
- operations IDs are ordered by operation timestamp ([a1ed6f9](https://github.com/garethgeorge/backrest/commit/a1ed6f90ba1d608e00c53221db45b67251085aa7))
- present list of operations on plan view ([6491dbe](https://github.com/garethgeorge/backrest/commit/6491dbed146967c0e12eee4392d1d12843dc7c5e))
- repo can be created through UI ([9ccade5](https://github.com/garethgeorge/backrest/commit/9ccade5ccd97f4e485d52ad5c675be6b0a4a1049))
- scaffolding basic UI structure ([1273f81](https://github.com/garethgeorge/backrest/commit/1273f8105a2549b0ccd0c7a588eb60646b66366e))
- show snapshots in sidenav ([1a9a5b6](https://github.com/garethgeorge/backrest/commit/1a9a5b60d24dd75752e5a3f84dd87af3e38422bb))
- snapshot items are viewable in the UI and minor element ordering fixes ([a333001](https://github.com/garethgeorge/backrest/commit/a33300175c645f31b95b3038de02821a1f3d5559))
- support ImportSnapshotOperation in oplog ([89f95b3](https://github.com/garethgeorge/backrest/commit/89f95b351fe250534cd39ac27ff34b2b148256e1))
- update getting started guide ([2c421d6](https://github.com/garethgeorge/backrest/commit/2c421d661501fa4a3120aa3f39937cd58b29c2dc))

### Bug Fixes

- build and test fixes ([4957496](https://github.com/garethgeorge/backrest/commit/49574967871494dcb5095e5699610097466f57f9))
- connectivity issues with embedded server ([482cc8e](https://github.com/garethgeorge/backrest/commit/482cc8ebbc93b919991f6566b212247c5874f70f))
- deadlock in snapshots ([93b2120](https://github.com/garethgeorge/backrest/commit/93b2120f74ea348e5084ab430573368bf4066eec))
- forget deadlocking and misc smaller bugs ([b7c633d](https://github.com/garethgeorge/backrest/commit/b7c633d021d68d4880a5f442ce70a858002b4af2))
- improve error message formatting ([ae33b01](https://github.com/garethgeorge/backrest/commit/ae33b01de408af3b1d711a369298a2782a24ad1e))
- improve operation ordering to fix snapshots indexed before forget operation ([#21](https://github.com/garethgeorge/backrest/issues/21)) ([b513b08](https://github.com/garethgeorge/backrest/commit/b513b08e51434c28c90f5f062b4ae292f6854f4e))
- improve UI performance ([8488d46](https://github.com/garethgeorge/backrest/commit/8488d461bd7ffec2e8171d67f83093c32c79073f))
- repo orchestrator tests ([d077fc8](https://github.com/garethgeorge/backrest/commit/d077fc83c97b7fbdbeda9702828c8780182b2616))
- restic fails to detect summary event for very short backups ([46b2a85](https://github.com/garethgeorge/backrest/commit/46b2a8567706ddb21cfcf3e18b57e16d50809b56))
- standardize on fully qualified snapshot_id and decouple protobufs from restic package ([e6031bf](https://github.com/garethgeorge/backrest/commit/e6031bfa543a7300e622c1b0f56efc6320e7611e))
- support more versions of restic ([0cdfd11](https://github.com/garethgeorge/backrest/commit/0cdfd115e29a0b08d5814e71c0f4a8f2baf52e90))
- task priority not taking effect ([af7462c](https://github.com/garethgeorge/backrest/commit/af7462cefb130153cdaaa08e8ebefefa40e80e49))
- time formatting in operation list ([53c7f12](https://github.com/garethgeorge/backrest/commit/53c7f1248f5284080fff872ac79b3996474412b3))
- UI layout adjustments ([7d1b95c](https://github.com/garethgeorge/backrest/commit/7d1b95c81f0f69840ce1d20cb0d4a4bb90011dc9))

## [0.2.0](https://github.com/garethgeorge/backrest/compare/v0.1.3...v0.2.0) (2023-12-03)

### Features

- forget soft-deletes operations associated with removed snapshots ([f3dc7ff](https://github.com/garethgeorge/backrest/commit/f3dc7ffd077fef67870852f8f4e8b9aa6c94806e))
- forget soft-deletes operations associated with removed snapshots ([38bc107](https://github.com/garethgeorge/backrest/commit/38bc107db394716e34245f1edefc5e4cf4a15333))
- improve oplist performance and display forget operations in oplist ([#22](https://github.com/garethgeorge/backrest/issues/22)) ([51b4921](https://github.com/garethgeorge/backrest/commit/51b49214e3d32cc4b28e13085bd196ba164a8c19))

### Bug Fixes

- forget deadlocking and misc smaller bugs ([b7c633d](https://github.com/garethgeorge/backrest/commit/b7c633d021d68d4880a5f442ce70a858002b4af2))
- improve operation ordering to fix snapshots indexed before forget operation ([#21](https://github.com/garethgeorge/backrest/issues/21)) ([b513b08](https://github.com/garethgeorge/backrest/commit/b513b08e51434c28c90f5f062b4ae292f6854f4e))
- task priority not taking effect ([af7462c](https://github.com/garethgeorge/backrest/commit/af7462cefb130153cdaaa08e8ebefefa40e80e49))
- UI layout adjustments ([7d1b95c](https://github.com/garethgeorge/backrest/commit/7d1b95c81f0f69840ce1d20cb0d4a4bb90011dc9))

## [0.2.0](https://github.com/garethgeorge/backrest/compare/v0.1.3...v0.2.0) (2023-12-02)

### Features

- forget soft-deletes operations associated with removed snapshots ([f3dc7ff](https://github.com/garethgeorge/backrest/commit/f3dc7ffd077fef67870852f8f4e8b9aa6c94806e))
- forget soft-deletes operations associated with removed snapshots ([38bc107](https://github.com/garethgeorge/backrest/commit/38bc107db394716e34245f1edefc5e4cf4a15333))

### Bug Fixes

- forget deadlocking and misc smaller bugs ([b7c633d](https://github.com/garethgeorge/backrest/commit/b7c633d021d68d4880a5f442ce70a858002b4af2))
- improve operation ordering to fix snapshots indexed before forget operation ([#21](https://github.com/garethgeorge/backrest/issues/21)) ([b513b08](https://github.com/garethgeorge/backrest/commit/b513b08e51434c28c90f5f062b4ae292f6854f4e))
- task priority not taking effect ([af7462c](https://github.com/garethgeorge/backrest/commit/af7462cefb130153cdaaa08e8ebefefa40e80e49))
