# CHANGELOG

<!-- version list -->

## v1.64.0 (2026-12-28)

### Features

- **cli**: Recover runs stopped during rollover handoff
  ([#447](https://github.com/igorrochap/syl/pull/447),
  [`401e5d9`](https://github.com/igorrochap/syl/commit/401e5d9ebcf359d03e2e3798b61f355a6ca65471))


## v1.63.2 (2026-12-25)

### Bug Fixes

- **orchestration**: Stop review on workspace trust requirement
  ([#446](https://github.com/igorrochap/syl/pull/446),
  [`fc7189e`](https://github.com/igorrochap/syl/commit/fc7189e36b7150035f3b2eb55164a13b61a52396))

### Chores

- **ci**: Run quality gate only on pull requests
  ([#429](https://github.com/igorrochap/syl/pull/429),
  [`5668988`](https://github.com/igorrochap/syl/commit/56689888dd6a0a233cc4d0dabb4182f15fa08246))

### Refactoring

- **evidence**: Extract evidence parsing and summarization
  ([#432](https://github.com/igorrochap/syl/pull/432),
  [`68fef10`](https://github.com/igorrochap/syl/commit/68fef10846d543b45f2307408d3c4faf40c1ca52))

- **harness**: Test transcript monitor without real processes
  ([#445](https://github.com/igorrochap/syl/pull/445),
  [`86175b6`](https://github.com/igorrochap/syl/commit/86175b6000efd8d9f2eef4bcad33219588936108))

- **orchestration**: Extract implementer turn into dedicated type
  ([#439](https://github.com/igorrochap/syl/pull/439),
  [`f1a21c7`](https://github.com/igorrochap/syl/commit/f1a21c788a9de99a2668064d8caa8b3a16feaad2))

- **orchestration**: Extract reviewer turn into dedicated type
  ([#438](https://github.com/igorrochap/syl/pull/438),
  [`5c5b4d6`](https://github.com/igorrochap/syl/commit/5c5b4d6bd7df37ab4a97d3c209ea91ed5ee110bc))

- **orchestration**: Extract shared execution and report logic
  ([#436](https://github.com/igorrochap/syl/pull/436),
  [`a59e14c`](https://github.com/igorrochap/syl/commit/a59e14c029125159c821b127e7684a4738240886))

- **orchestration**: Give the gate cycle its own type
  ([#440](https://github.com/igorrochap/syl/pull/440),
  [`2a26bcb`](https://github.com/igorrochap/syl/commit/2a26bcbe1aef0f9c894c7d2638903d75dd8d39b3))

- **orchestration**: Rename attachments field for clarity
  ([#434](https://github.com/igorrochap/syl/pull/434),
  [`198ca1e`](https://github.com/igorrochap/syl/commit/198ca1efeccaa74a649f9fd523bdd884c062a1b5))

- **orchestration**: Rename attachments field for clarity
  ([#433](https://github.com/igorrochap/syl/pull/433),
  [`4f9f3be`](https://github.com/igorrochap/syl/commit/4f9f3bef0f4accee10cecd39401d82b98f183206))

- **orchestration**: Rename implementer turn struct and helper
  ([#439](https://github.com/igorrochap/syl/pull/439),
  [`f1a21c7`](https://github.com/igorrochap/syl/commit/f1a21c788a9de99a2668064d8caa8b3a16feaad2))

- **orchestration**: Replace parameter bag with implement loop type
  ([#441](https://github.com/igorrochap/syl/pull/441),
  [`629f45c`](https://github.com/igorrochap/syl/commit/629f45c10bd6f335571cfe0deefc9682bcc07849))

- **orchestration**: Separate concerns in conversation.go
  ([#434](https://github.com/igorrochap/syl/pull/434),
  [`198ca1e`](https://github.com/igorrochap/syl/commit/198ca1efeccaa74a649f9fd523bdd884c062a1b5))

- **orchestration**: Separate concerns in review module
  ([#435](https://github.com/igorrochap/syl/pull/435),
  [`1c31938`](https://github.com/igorrochap/syl/commit/1c31938676896d9fc57e17b8edfd3966043afc6a))

- **orchestration**: Separate publishing steps from text formatting
  ([#434](https://github.com/igorrochap/syl/pull/434),
  [`198ca1e`](https://github.com/igorrochap/syl/commit/198ca1efeccaa74a649f9fd523bdd884c062a1b5))

- **orchestration**: Separate publishing steps from text formatting
  ([#433](https://github.com/igorrochap/syl/pull/433),
  [`4f9f3be`](https://github.com/igorrochap/syl/commit/4f9f3bef0f4accee10cecd39401d82b98f183206))

- **orchestration**: Turn recovery into implement entry position
  ([#442](https://github.com/igorrochap/syl/pull/442),
  [`d5fcabd`](https://github.com/igorrochap/syl/commit/d5fcabd7d25880af1425e135eb824b04929f94dd))

- **quality**: Add file size limit and stabilize test suite timeouts
  ([#443](https://github.com/igorrochap/syl/pull/443),
  [`57b7714`](https://github.com/igorrochap/syl/commit/57b77149741c8d922a7198a8f1bf0e1eaf8fde45))

- **quality**: Share test run between tests and coverage gates
  ([#430](https://github.com/igorrochap/syl/pull/430),
  [`c936bd6`](https://github.com/igorrochap/syl/commit/c936bd6dee021ef2ed97bb7d9726592c2be50052))

### Testing

- **cli**: Add comprehensive tests for recovery behavior
  ([#437](https://github.com/igorrochap/syl/pull/437),
  [`6407236`](https://github.com/igorrochap/syl/commit/6407236e3956ccbc9806190035b170308f7b7132))

- **cli**: Run internal/cli and scripts tests in parallel
  ([#431](https://github.com/igorrochap/syl/pull/431),
  [`0bf046c`](https://github.com/igorrochap/syl/commit/0bf046cd5f1cc062cb22705e15e7e7cecafd7127))


## v1.63.1 (2026-12-22)

### Bug Fixes

- **scripts**: Fix race condition in concurrent quality test trap
  ([#428](https://github.com/igorrochap/syl/pull/428),
  [`d7c0a1f`](https://github.com/igorrochap/syl/commit/d7c0a1fba4bfc361b7ea742b0315f3af30ec5eec))


## v1.63.0 (2026-12-22)

### Documentation

- **usage**: Document turn key mapping and rollover logic
  ([#410](https://github.com/igorrochap/syl/pull/410),
  [`fc224c1`](https://github.com/igorrochap/syl/commit/fc224c16a8a824c84176e8b190424cd366233dbb))

### Features

- **orchestration**: Support incomplete implementer work continuation
  ([#410](https://github.com/igorrochap/syl/pull/410),
  [`fc224c1`](https://github.com/igorrochap/syl/commit/fc224c16a8a824c84176e8b190424cd366233dbb))


## v1.62.0 (2026-12-22)

### Features

- **orchestration**: Update gate attempt prompts to complete tickets
  ([#409](https://github.com/igorrochap/syl/pull/409),
  [`b099382`](https://github.com/igorrochap/syl/commit/b099382a4f7bf429bf62d8e7b721c84b6954a7e6))


## v1.61.0 (2026-12-22)

### Bug Fixes

- **orchestration**: Improve PR format and evidence summary handling
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))

- **orchestration**: Preserve code spans in evidence field values
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))

- **orchestration**: Preserve line and list structure in evidence summary
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))

### Features

- **orchestration**: Append referenced local files to evidence summary
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))

- **orchestration**: Render non-blocking findings under a headed section
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))

### Refactoring

- **orchestration**: Enhance evidence summary formatting and truncation
  ([#408](https://github.com/igorrochap/syl/pull/408),
  [`3774016`](https://github.com/igorrochap/syl/commit/37740162a0bc9580008c7966e30bca5888efc257))


## v1.60.0 (2026-12-21)

### Features

- **harness**: Support custom Claude config directory
  ([#400](https://github.com/igorrochap/syl/pull/400),
  [`1f780fe`](https://github.com/igorrochap/syl/commit/1f780fecf280dbc4ed958dd9ef6baca389b48b81))


## v1.59.1 (2026-12-21)

### Bug Fixes

- **initializer**: Relocate skills lock and remove root syl records
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))

- **initializer**: Remove syl records from root lock
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))

### Refactoring

- **cli**: Relocate skills lock to .syl directory
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))

- **initializer**: Improve skills lock validation
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))

- **initializer**: Remove old records from root skills-lock.json
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))

### Testing

- **cli**: Add coverage for sync lock preservation
  ([#393](https://github.com/igorrochap/syl/pull/393),
  [`9064b60`](https://github.com/igorrochap/syl/commit/9064b6050d3314d58a962b51bc24dffb0a2c78b3))


## v1.59.0 (2026-12-17)

### Bug Fixes

- **initializer**: Handle git diff pager pipe close
  ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

### Features

- **cli**: Add --diff flag to sync command ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **cli**: Add --overwrite-local flag for syl sync
  ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **cli**: Add check flag to syl sync ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **cli**: Simplify sync report and add file diff stats
  ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **initializer**: Use TUI multi-select for sync decisions
  ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **sync**: Add --only flag to limit sync scope ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))

- **sync**: Add improvements and new flags for sync operations
  ([#388](https://github.com/igorrochap/syl/pull/388),
  [`e0aacca`](https://github.com/igorrochap/syl/commit/e0aacca4e82623acf27df15b484047170676be2b))


## v1.58.0 (2026-12-16)

### Bug Fixes

- **scripts**: Increase worker shutdown grace period
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

### Features

- **cli**: Add dry-run option to syl init ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **cli**: Customize only selected roles during initialization
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **cli**: Enhance init command capabilities and options
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **cli**: Enhance init command with detailed summary and next steps
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **cli**: Seed init answers from a config file ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **cli**: Support non-interactive project initialization
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **config**: Add model catalog and prompt validation
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **config**: Initialize model catalog and prompt validation
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **init**: Apply probe validation to seeded configuration defaults
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

- **initializer**: Annotate harness and tracker choices in init
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

### Refactoring

- **cli**: Simplify review tracker resolution ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))

### Testing

- **cli**: Synchronize PTY test reads and fix dry-run wizard flow
  ([#381](https://github.com/igorrochap/syl/pull/381),
  [`7ee4cef`](https://github.com/igorrochap/syl/commit/7ee4ceffb2dcc92ac77ee67757b22774b9258bd9))


## v1.57.1 (2026-12-13)

### Bug Fixes

- **orchestration**: Recover from malformed findings in reviewer verdicts
  ([#360](https://github.com/igorrochap/syl/pull/360),
  [`3993af1`](https://github.com/igorrochap/syl/commit/3993af1db0b4a7f25477e3cfa2ac07b1af9a84a1))


## v1.57.0 (2026-12-11)

### Features

- **harness**: Map Codex sub-agent events to child spans
  ([#359](https://github.com/igorrochap/syl/pull/359),
  [`a6ae909`](https://github.com/igorrochap/syl/commit/a6ae909ad25c3dc7bc699e3f25df66800c39ea7b))

- **harness**: Refine spans and TUI for sub-agents and compactions
  ([#359](https://github.com/igorrochap/syl/pull/359),
  [`a6ae909`](https://github.com/igorrochap/syl/commit/a6ae909ad25c3dc7bc699e3f25df66800c39ea7b))

- **orchestration**: Annotate activity spans with session compactions
  ([#359](https://github.com/igorrochap/syl/pull/359),
  [`a6ae909`](https://github.com/igorrochap/syl/commit/a6ae909ad25c3dc7bc699e3f25df66800c39ea7b))

- **orchestration**: Show rollover handoff turn as an activity span
  ([#359](https://github.com/igorrochap/syl/pull/359),
  [`a6ae909`](https://github.com/igorrochap/syl/commit/a6ae909ad25c3dc7bc699e3f25df66800c39ea7b))


## v1.56.0 (2026-12-09)

### Bug Fixes

- **cli**: Validate predecessor recovery requirements
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **orchestration**: Handle harness changes and fallbacks in recovery
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **test**: Increase timeout for activity span resize test
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

### Chores

- **config**: Ignore local AI agent documentation files
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

### Documentation

- **adr**: Add ADR-0010 for recovery runs ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

### Features

- **cli**: Add syl recover command to continue interrupted runs
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **cli**: Enhance recover command target selection
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **cli**: Introduce recovery runs to resume interrupted workflows
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **cli**: Point users to syl recover on broken runs
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **cli**: Support recovery re-entry for gating, reviewing, and awaiting-answer states
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **orchestration**: Support publication recovery without restarting steps
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

- **orchestration**: Support recovery chain links and derived liveness
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))

### Refactoring

- **readmodel**: Extract record loading into runrecord package
  ([#355](https://github.com/igorrochap/syl/pull/355),
  [`4f44d27`](https://github.com/igorrochap/syl/commit/4f44d27f02339e38f49d50f2c7f4336250bbc553))


## v1.55.2 (2026-12-07)

### Bug Fixes

- **scripts**: Prevent go test from inheriting private git index
  ([#338](https://github.com/igorrochap/syl/pull/338),
  [`95d28d7`](https://github.com/igorrochap/syl/commit/95d28d75079677ff00f172fa27aec05f812052f0))


## v1.55.1 (2026-12-07)

### Bug Fixes

- **quality**: Examine untracked files in gates ([#337](https://github.com/igorrochap/syl/pull/337),
  [`60e5cab`](https://github.com/igorrochap/syl/commit/60e5cab636b9886dd13c3f90f496f6c27e5fc8e0))


## v1.55.0 (2026-12-07)

### Features

- **orchestration**: Write live transcript file for agent spans
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **ui**: Wait for terminal size to settle on boundary calls
  ([#332](https://github.com/igorrochap/syl/pull/332),
  [`b4b365b`](https://github.com/igorrochap/syl/commit/b4b365b0263a8d9eb5bc934e84b965157b7936f0))

- **web**: Add new spans and web interaction features
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Add span hover panels for transcripts
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Add web-based question and answer capability for runs
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Answer role questions from the web run page
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Reveal span transcripts on hover on run page
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Show activity spans on run page (#304)
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

### Refactoring

- **runrecord**: Refactor question answer submission logic
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))

- **web**: Extract span validation and panel logic
  ([#336](https://github.com/igorrochap/syl/pull/336),
  [`f1da738`](https://github.com/igorrochap/syl/commit/f1da738215406cd9d4b218e8bf1c58047f8fcb26))


## v1.54.2 (2026-12-02)

### Bug Fixes

- **ui**: Preserve transcript lines during terminal resize
  ([#331](https://github.com/igorrochap/syl/pull/331),
  [`24de40b`](https://github.com/igorrochap/syl/commit/24de40b1c19bb8dc2c3fea61379855076ae844fa))


## v1.54.1 (2026-12-02)

### Bug Fixes

- **ui**: Keep activity span elapsed times on the wall clock
  ([#330](https://github.com/igorrochap/syl/pull/330),
  [`410a9ae`](https://github.com/igorrochap/syl/commit/410a9aec22a97ec4c9b47b01b49656da192eb7e6))

- **ui**: Wait for terminal size to settle before redrawing activity span
  ([#330](https://github.com/igorrochap/syl/pull/330),
  [`410a9ae`](https://github.com/igorrochap/syl/commit/410a9aec22a97ec4c9b47b01b49656da192eb7e6))


## v1.54.0 (2026-11-29)

### Features

- **harness**: Fail early when harness requires workspace trust
  ([#325](https://github.com/igorrochap/syl/pull/325),
  [`9da3219`](https://github.com/igorrochap/syl/commit/9da32190d834f111e0863255e3903ec8c4c0ccfd))


## v1.53.0 (2026-11-28)

### Documentation

- **tickets**: Update guidelines for behavior-based sizing
  ([#324](https://github.com/igorrochap/syl/pull/324),
  [`e410ced`](https://github.com/igorrochap/syl/commit/e410ced3a307d2c574446852bae0a849961d498a))

- **tickets**: Update guidelines for source quotes
  ([#324](https://github.com/igorrochap/syl/pull/324),
  [`e410ced`](https://github.com/igorrochap/syl/commit/e410ced3a307d2c574446852bae0a849961d498a))

### Features

- **tickets**: Update guidelines for behavior-based sizing
  ([#324](https://github.com/igorrochap/syl/pull/324),
  [`e410ced`](https://github.com/igorrochap/syl/commit/e410ced3a307d2c574446852bae0a849961d498a))


## v1.52.2 (2026-11-28)

### Bug Fixes

- **ui**: Preserve anchored activity span consistency on resize
  ([#323](https://github.com/igorrochap/syl/pull/323),
  [`8cb418d`](https://github.com/igorrochap/syl/commit/8cb418da1b1f5d8a2f07a07c8fe3a37e3d35e179))


## v1.52.1 (2026-11-28)

### Bug Fixes

- **ui**: Redraw activity span in place on terminal resize
  ([#322](https://github.com/igorrochap/syl/pull/322),
  [`a2144fc`](https://github.com/igorrochap/syl/commit/a2144fc5c36cbc65de79e22c6cf735a3f64ca4f0))


## v1.52.0 (2026-11-27)

### Features

- **config**: Add opt-in implementer rollover setting
  ([#314](https://github.com/igorrochap/syl/pull/314),
  [`40b616b`](https://github.com/igorrochap/syl/commit/40b616b0ba0a4fc246dfba4885d2cc6aae3170db))

- **orchestration**: Add opt-in implementer rollover at iteration boundaries
  ([#314](https://github.com/igorrochap/syl/pull/314),
  [`40b616b`](https://github.com/igorrochap/syl/commit/40b616b0ba0a4fc246dfba4885d2cc6aae3170db))

- **usage**: Track codex usage per iteration ([#314](https://github.com/igorrochap/syl/pull/314),
  [`40b616b`](https://github.com/igorrochap/syl/commit/40b616b0ba0a4fc246dfba4885d2cc6aae3170db))

### Refactoring

- **orchestration**: Roll over implementer at iteration boundaries
  ([#314](https://github.com/igorrochap/syl/pull/314),
  [`40b616b`](https://github.com/igorrochap/syl/commit/40b616b0ba0a4fc246dfba4885d2cc6aae3170db))

### Testing

- **orchestration**: Tolerate variable span durations in tests
  ([#314](https://github.com/igorrochap/syl/pull/314),
  [`40b616b`](https://github.com/igorrochap/syl/commit/40b616b0ba0a4fc246dfba4885d2cc6aae3170db))


## v1.51.0 (2026-11-25)

### Bug Fixes

- **ui**: Apply muted color tone to activity span lines
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

### Features

- **orchestration**: Show deterministic Activity spans
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **orchestration**: Show failure tail and stall recovery on spans
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **orchestration**: Show Role questions as awaiting-answer child spans
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **orchestration**: Show sub-agent child spans under role spans
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **orchestration**: Support span failure display and stall recovery
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **ui**: Add compact activity span view and record activity log
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **ui**: Add semantic styling for verdicts and activity spans
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

### Refactoring

- **codex**: Inject home directory into adapter ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **orchestration**: Record worktree preparation activity
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **runrecord**: Inject file system into activity reader
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **ui**: Refactor activity span view and add geometry tests
  ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))

- **ui**: Render tool gists on separate rows ([#313](https://github.com/igorrochap/syl/pull/313),
  [`15b31ad`](https://github.com/igorrochap/syl/commit/15b31add3ea746b98cef9550ad4e5e730a2cc81a))


## v1.50.0 (2026-11-23)

### Features

- **orchestration**: Show compact Activity span progress by default; `--verbose` streams assistant prose and tool lines under the spans, while `--raw` passes harness output through unchanged

- **orchestration**: Add verification section to published pull requests
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **orchestration**: Attach evidence images after PR creation
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **orchestration**: Attach PR-worthy Evidence images after PR creation
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **orchestration**: Include review evidence in prompts and review rules
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **orchestration**: Record evidence with a vendored verify skill
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **verification**: Add verification and evidence features
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

### Refactoring

- **orchestration**: Format evidence exercises as multi-line lists
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))

- **orchestration**: Rewrite local evidence links to plain text
  ([#293](https://github.com/igorrochap/syl/pull/293),
  [`879fb36`](https://github.com/igorrochap/syl/commit/879fb364deb94657bfd81e962621685e66972834))


## v1.49.0 (2026-11-21)

### Features

- **config**: Flag protected-path changes to the reviewer
  ([#285](https://github.com/igorrochap/syl/pull/285),
  [`e532469`](https://github.com/igorrochap/syl/commit/e532469a4b98e703d1ac11e9a010ec90d2bfc1a8))


## v1.48.1 (2026-11-21)

### Bug Fixes

- **review**: Prevent dropped findings in report relay
  ([#284](https://github.com/igorrochap/syl/pull/284),
  [`40e2931`](https://github.com/igorrochap/syl/commit/40e2931fc1be8c67111cf13c03d04c13848461f3))


## v1.48.0 (2026-11-21)

### Features

- **orchestration**: Add nit budget configuration and enforcement
  ([#283](https://github.com/igorrochap/syl/pull/283),
  [`575aaf1`](https://github.com/igorrochap/syl/commit/575aaf11109998d9f8e7adc1f66093ca045df168))


## v1.47.0 (2026-11-19)

### Features

- **orchestration**: Support nit carryover in review loops
  ([#282](https://github.com/igorrochap/syl/pull/282),
  [`ef29a21`](https://github.com/igorrochap/syl/commit/ef29a21bd565a91be790dda87161390259fa602b))

### Refactoring

- **orchestration**: Pass implementer feed paths to review prompts
  ([#282](https://github.com/igorrochap/syl/pull/282),
  [`ef29a21`](https://github.com/igorrochap/syl/commit/ef29a21bd565a91be790dda87161390259fa602b))


## v1.46.0 (2026-11-19)

### Documentation

- **skill**: Clarify aggregation rules for findings in code review
  ([#281](https://github.com/igorrochap/syl/pull/281),
  [`92d44ee`](https://github.com/igorrochap/syl/commit/92d44ee8dce354b6b60f7c38ebd264abf3a48b87))

### Features

- **review**: Add severity rubric to code-review skill
  ([#281](https://github.com/igorrochap/syl/pull/281),
  [`92d44ee`](https://github.com/igorrochap/syl/commit/92d44ee8dce354b6b60f7c38ebd264abf3a48b87))


## v1.45.0 (2026-11-19)

### Features

- **orchestration**: Run branch-point Gate after each implementer turn
  ([#276](https://github.com/igorrochap/syl/pull/276),
  [`9239e1a`](https://github.com/igorrochap/syl/commit/9239e1acdf6e2e09eca24de6b2fc5eabf97df55e))


## v1.44.0 (2026-11-18)

### Features

- **scripts**: Run quality gates concurrently ([#275](https://github.com/igorrochap/syl/pull/275),
  [`7942611`](https://github.com/igorrochap/syl/commit/7942611d2680d1864a0f774faef45709974b9082))

### Refactoring

- **scripts**: Improve concurrency and signal handling in quality checks
  ([#275](https://github.com/igorrochap/syl/pull/275),
  [`7942611`](https://github.com/igorrochap/syl/commit/7942611d2680d1864a0f774faef45709974b9082))


## v1.43.0 (2026-11-18)

### Bug Fixes

- **orchestration**: Validate finding locations against worktree
  ([#274](https://github.com/igorrochap/syl/pull/274),
  [`4f6eaef`](https://github.com/igorrochap/syl/commit/4f6eaefffecc920ff35c368038264b622a7dbb98))

### Features

- **orchestration**: Validate finding locations against worktree
  ([#274](https://github.com/igorrochap/syl/pull/274),
  [`4f6eaef`](https://github.com/igorrochap/syl/commit/4f6eaefffecc920ff35c368038264b622a7dbb98))

### Refactoring

- **orchestration**: Improve finding location verification logic
  ([#274](https://github.com/igorrochap/syl/pull/274),
  [`4f6eaef`](https://github.com/igorrochap/syl/commit/4f6eaefffecc920ff35c368038264b622a7dbb98))


## v1.42.0 (2026-11-18)

### Bug Fixes

- **orchestration**: Enforce file-relative line numbers in review prompts
  ([#273](https://github.com/igorrochap/syl/pull/273),
  [`6fdd9f6`](https://github.com/igorrochap/syl/commit/6fdd9f6017c934560a90d27e0a746cb744fa2319))

### Features

- **orchestration**: Enforce file-relative line numbers in review prompts
  ([#273](https://github.com/igorrochap/syl/pull/273),
  [`6fdd9f6`](https://github.com/igorrochap/syl/commit/6fdd9f6017c934560a90d27e0a746cb744fa2319))

### Refactoring

- **orchestration**: Update review finding instructions and tests
  ([#273](https://github.com/igorrochap/syl/pull/273),
  [`6fdd9f6`](https://github.com/igorrochap/syl/commit/6fdd9f6017c934560a90d27e0a746cb744fa2319))


## v1.41.0 (2026-11-18)

### Documentation

- **adr**: Add ADR 0007 for orchestrator-run branch-point gates
  ([`0e65290`](https://github.com/igorrochap/syl/commit/0e65290a499b3811cd3ab504b28fca2eb93cad2d))

### Features

- **cli**: Support concurrent quality gates and summary format
  ([#270](https://github.com/igorrochap/syl/pull/270),
  [`bee8259`](https://github.com/igorrochap/syl/commit/bee82592cdce2ca818be963261121eb90d237f6d))

### Testing

- **cli**: Improve reliability of concurrent quality gates
  ([#270](https://github.com/igorrochap/syl/pull/270),
  [`bee8259`](https://github.com/igorrochap/syl/commit/bee82592cdce2ca818be963261121eb90d237f6d))


## v1.40.0 (2026-11-17)

### Bug Fixes

- **cli**: Configure default main branch in tests
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

### Features

- Generate the publication commit and pull request text with commitgen
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

- Report --pr-on-approve publication failures step by step (#240)
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

- **cli**: Add pull request publishing on approval
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

- **cli**: Support draft merge requests for GitLab tracker
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

- **config**: Add publication language per project
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))

### Refactoring

- **tracker**: Extract pull request command generation
  ([#260](https://github.com/igorrochap/syl/pull/260),
  [`5f52109`](https://github.com/igorrochap/syl/commit/5f52109d6b6d4bcc0040fd48bcc5170f4092de91))


## v1.39.5 (2026-11-10)

### Bug Fixes

- **ci**: Report required quality-gate check after parallel gates
  ([#254](https://github.com/igorrochap/syl/pull/254),
  [`a36a869`](https://github.com/igorrochap/syl/commit/a36a8690ad3329913ccf35554141a7ba578356a8))

### Refactoring

- **ci**: Parallelize quality gate checks ([#254](https://github.com/igorrochap/syl/pull/254),
  [`a36a869`](https://github.com/igorrochap/syl/commit/a36a8690ad3329913ccf35554141a7ba578356a8))

- **orchestration**: Improve stalled session recovery prompt
  ([#253](https://github.com/igorrochap/syl/pull/253),
  [`b68a80f`](https://github.com/igorrochap/syl/commit/b68a80f82187c6541251c04dd50b4962d6926235))


## v1.39.4 (2026-11-09)

### Bug Fixes

- **harness**: Replace idle timeout with no-progress limit
  ([#252](https://github.com/igorrochap/syl/pull/252),
  [`2b571d6`](https://github.com/igorrochap/syl/commit/2b571d68cde97d9a39cc1dcf45e47c55563df0e7))


## v1.39.3 (2026-11-06)

### Bug Fixes

- **claude**: Detect and recover stalled sessions
  ([#251](https://github.com/igorrochap/syl/pull/251),
  [`f44f151`](https://github.com/igorrochap/syl/commit/f44f1517e36b204b412007721263a498b37e90b8))


## v1.39.2 (2026-11-03)

### Bug Fixes

- **harness**: Summarize session state and persist failed turns
  ([#250](https://github.com/igorrochap/syl/pull/250),
  [`edbc183`](https://github.com/igorrochap/syl/commit/edbc1839bc52885bef208f1c8d2e3bfc44ef0c75))


## v1.39.1 (2026-11-03)

### Bug Fixes

- **harness**: Reset idle timeout on subagent activity
  ([#249](https://github.com/igorrochap/syl/pull/249),
  [`a2db932`](https://github.com/igorrochap/syl/commit/a2db9323156cec1e3810724bf2e08450d07f6b1b))


## v1.39.0 (2026-10-08)

### Features

- **cli**: Add --no-remote flag for planning ([#238](https://github.com/igorrochap/syl/pull/238),
  [`b60c594`](https://github.com/igorrochap/syl/commit/b60c594f41840d5c58864ae7c602ed772f52cd15))

- **orchestration**: Add remote repository setup guidance
  ([#238](https://github.com/igorrochap/syl/pull/238),
  [`b60c594`](https://github.com/igorrochap/syl/commit/b60c594f41840d5c58864ae7c602ed772f52cd15))

- **orchestration,cli**: Add flag and remote repository setup guidance
  ([#238](https://github.com/igorrochap/syl/pull/238),
  [`b60c594`](https://github.com/igorrochap/syl/commit/b60c594f41840d5c58864ae7c602ed772f52cd15))


## v1.38.0 (2026-10-07)

### Features

- **config**: Add sandbox mode configuration to roles
  ([#233](https://github.com/igorrochap/syl/pull/233),
  [`c3a7bac`](https://github.com/igorrochap/syl/commit/c3a7bace9cedce8cb2491d2ad6dfae267c482ea0))

- **config**: Add sandbox mode for session execution
  ([#233](https://github.com/igorrochap/syl/pull/233),
  [`c3a7bac`](https://github.com/igorrochap/syl/commit/c3a7bace9cedce8cb2491d2ad6dfae267c482ea0))

- **config**: Implement granular sandbox mode for session execution
  ([#233](https://github.com/igorrochap/syl/pull/233),
  [`c3a7bac`](https://github.com/igorrochap/syl/commit/c3a7bace9cedce8cb2491d2ad6dfae267c482ea0))

- **harness**: Pass sandbox mode to codex sessions
  ([#233](https://github.com/igorrochap/syl/pull/233),
  [`c3a7bac`](https://github.com/igorrochap/syl/commit/c3a7bace9cedce8cb2491d2ad6dfae267c482ea0))

- **ui**: Disable sandbox mode for Claude in config
  ([#233](https://github.com/igorrochap/syl/pull/233),
  [`c3a7bac`](https://github.com/igorrochap/syl/commit/c3a7bace9cedce8cb2491d2ad6dfae267c482ea0))


## v1.37.0 (2026-10-01)

### Bug Fixes

- **harness**: Differentiate completion signals for Claude
  ([#224](https://github.com/igorrochap/syl/pull/224),
  [`55368db`](https://github.com/igorrochap/syl/commit/55368db8aa76106de92a0de6186d47ba652cb723))

- **orchestration**: Report uncommitted work on failure
  ([#224](https://github.com/igorrochap/syl/pull/224),
  [`55368db`](https://github.com/igorrochap/syl/commit/55368db8aa76106de92a0de6186d47ba652cb723))

- **orchestration, claude, harness**: Enhance error reporting and session lifecycle
  ([#224](https://github.com/igorrochap/syl/pull/224),
  [`55368db`](https://github.com/igorrochap/syl/commit/55368db8aa76106de92a0de6186d47ba652cb723))

### Features

- **claude**: Improve idle-timeout error reporting
  ([#224](https://github.com/igorrochap/syl/pull/224),
  [`55368db`](https://github.com/igorrochap/syl/commit/55368db8aa76106de92a0de6186d47ba652cb723))


## v1.36.0 (2026-09-30)

### Bug Fixes

- **runrecord**: Refactor artifact parsing and fix CI failure
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

### Documentation

- **adr**: Document syl home as a value ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

### Features

- **cli**: Display dashboard summary on startup ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **ui**: Add actions to dismiss runs and forget projects
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **ui**: Add dedicated run details page ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **ui**: Add local overview web panel ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **ui**: Add project history page ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **ui**: Implement comprehensive local web dashboard
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **web**: Add project configuration editor ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **web**: Improve error feedback for invalid configurations
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

### Refactoring

- **config**: Introduce configview module ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **core**: Abstract atomic file writing logic ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **core**: Add sylhome package for centralized registry and runmarker handling
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **core**: Create runrecord module for durable run storage
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **orchestration**: Decouple run recording from disk operations
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **readmodel**: Improve code modularity and readability
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **run**: Centralize run status observation ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **runrecord**: Extract legacy status logic ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **web**: Extract view models into pageview package
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

### Testing

- **config**: Add missing validation and error handling tests
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))

- **web**: Add unit tests for display helpers and handlers
  ([#220](https://github.com/igorrochap/syl/pull/220),
  [`b7cfb59`](https://github.com/igorrochap/syl/commit/b7cfb5990a0a05e9492ffaa723230489a418e214))


## v1.35.1 (2026-09-29)

### Bug Fixes

- **tracker**: Improve GitLab status update reliability
  ([#211](https://github.com/igorrochap/syl/pull/211),
  [`b3459ef`](https://github.com/igorrochap/syl/commit/b3459ef672e66ca0a00e8b9713d13efbad0f261e))


## v1.35.0 (2026-09-23)

### Features

- **orchestration**: Track active runs via file markers
  ([#192](https://github.com/igorrochap/syl/pull/192),
  [`437a4c7`](https://github.com/igorrochap/syl/commit/437a4c7c83c1cacce03bf46277210fe4a360ee50))


## v1.34.1 (2026-09-23)

### Bug Fixes

- **codex**: Improve session persistence and error handling
  ([#191](https://github.com/igorrochap/syl/pull/191),
  [`378aa43`](https://github.com/igorrochap/syl/commit/378aa43694e22dd764b3890e0948a93bf6e8e971))


## v1.34.0 (2026-09-23)

### Features

- **orchestration**: Track and persist run state
  ([#190](https://github.com/igorrochap/syl/pull/190),
  [`7c1f92d`](https://github.com/igorrochap/syl/commit/7c1f92dff97713dd8261247fea5926fd8cd2e632))

### Testing

- **runstate**: Add test for New state initialization
  ([#190](https://github.com/igorrochap/syl/pull/190),
  [`7c1f92d`](https://github.com/igorrochap/syl/commit/7c1f92dff97713dd8261247fea5926fd8cd2e632))


## v1.33.1 (2026-09-23)

### Bug Fixes

- **codex**: Fix CLI argument ordering for resume command
  ([#189](https://github.com/igorrochap/syl/pull/189),
  [`9550589`](https://github.com/igorrochap/syl/commit/9550589465343e4ffc334c8826e43831d08bc9d2))


## v1.33.0 (2026-09-23)

### Documentation

- **glossary**: Add terminology and architecture ADRs
  ([`511cacc`](https://github.com/igorrochap/syl/commit/511cacca2c902f2034c2787509e5a2a446ab324d))

### Features

- **registry**: Implement local project registry
  ([#188](https://github.com/igorrochap/syl/pull/188),
  [`b1a74cf`](https://github.com/igorrochap/syl/commit/b1a74cff6ce239ad204bd0d6942ff72ecd5e2c9f))


## v1.32.0 (2026-09-21)

### Features

- **orchestration**: Support context rollover via handoff files
  ([#178](https://github.com/igorrochap/syl/pull/178),
  [`496aac5`](https://github.com/igorrochap/syl/commit/496aac5e191581fafc948b9a8434faa9a180880d))

- **orchestration**: Support session resumption and context rollover
  ([#178](https://github.com/igorrochap/syl/pull/178),
  [`496aac5`](https://github.com/igorrochap/syl/commit/496aac5e191581fafc948b9a8434faa9a180880d))

- **orchestration**: Support session resumption for implementer role
  ([#178](https://github.com/igorrochap/syl/pull/178),
  [`496aac5`](https://github.com/igorrochap/syl/commit/496aac5e191581fafc948b9a8434faa9a180880d))


## v1.31.0 (2026-09-20)

### Documentation

- **context**: Document implementer session rollover
  ([`0c85c1c`](https://github.com/igorrochap/syl/commit/0c85c1c9c9654545664b183646e9727c8a541925))

### Features

- **skill**: Update handoff functionality and scope
  ([#175](https://github.com/igorrochap/syl/pull/175),
  [`b2662ef`](https://github.com/igorrochap/syl/commit/b2662efdc2856d6eb55af72123269d2fe083546a))


## v1.30.0 (2026-09-09)

### Features

- **cli**: Add resume command ([#170](https://github.com/igorrochap/syl/pull/170),
  [`3657a7a`](https://github.com/igorrochap/syl/commit/3657a7a3603a8802d5b02b24d0cc1b9dc25601f4))

- **cli**: Add support for filtering resumes by ticket and iteration
  ([#170](https://github.com/igorrochap/syl/pull/170),
  [`3657a7a`](https://github.com/igorrochap/syl/commit/3657a7a3603a8802d5b02b24d0cc1b9dc25601f4))

- **cli**: Implement resume command with filtering options
  ([#170](https://github.com/igorrochap/syl/pull/170),
  [`3657a7a`](https://github.com/igorrochap/syl/commit/3657a7a3603a8802d5b02b24d0cc1b9dc25601f4))


## v1.29.0 (2026-09-06)

### Features

- **orchestration**: Record environment metadata in run artifacts
  ([#167](https://github.com/igorrochap/syl/pull/167),
  [`0c80ee6`](https://github.com/igorrochap/syl/commit/0c80ee61a3fa8a65435d30468c13ac44be18416c))


## v1.28.1 (2026-09-06)

### Bug Fixes

- **orchestration**: Persist sessions synchronously
  ([#166](https://github.com/igorrochap/syl/pull/166),
  [`c58d3f2`](https://github.com/igorrochap/syl/commit/c58d3f23f12c822b9af8a84a7bfcf71b3bf23f2a))


## v1.28.0 (2026-09-06)

### Features

- **harness**: Add AttachSession to adapter interface
  ([#165](https://github.com/igorrochap/syl/pull/165),
  [`43a1f66`](https://github.com/igorrochap/syl/commit/43a1f6607fdd502761e74cf8742c58b9f27dfd4b))


## v1.27.0 (2026-09-04)

### Bug Fixes

- **ui**: Preserve assistant state during tool execution
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

### Code Style

- **ui**: Fix indentation in activityLine struct
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Update primary brand color ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

### Features

- **cli**: Add role configuration wizard ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Add automatic separator between assistant messages
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Add role-based activity indicators ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Implement consistent terminal renderer
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Improve elapsed time duration formatting
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Overhaul CLI rendering engine and activity presentation
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

### Refactoring

- **cli**: Overhaul UI rendering and stream presentation
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Integrate custom renderer across CLI commands
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Modularize prose stream rendering ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

- **ui**: Remove spinner and role labels ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))

### Testing

- **core**: Add error propagation tests for UI rendering
  ([#159](https://github.com/igorrochap/syl/pull/159),
  [`c9ae355`](https://github.com/igorrochap/syl/commit/c9ae35577169e875da6bacaefd5ae32266753104))


## v1.26.3 (2026-09-02)

### Bug Fixes

- **cli**: Ensure output formatting consistency ([#143](https://github.com/igorrochap/syl/pull/143),
  [`ab57792`](https://github.com/igorrochap/syl/commit/ab577927077ba07445b45915d82677ec035aab44))


## v1.26.2 (2026-09-02)

### Bug Fixes

- **tracker**: Add hex prefix to GitLab label colors
  ([#142](https://github.com/igorrochap/syl/pull/142),
  [`59136af`](https://github.com/igorrochap/syl/commit/59136af1825b906e32eb23026e765a90bd435b70))

- **tracker**: Correct GitLab label color format
  ([#142](https://github.com/igorrochap/syl/pull/142),
  [`59136af`](https://github.com/igorrochap/syl/commit/59136af1825b906e32eb23026e765a90bd435b70))


## v1.26.1 (2026-09-02)

### Bug Fixes

- **cli**: Update implementation loop to track latest iteration nits
  ([#141](https://github.com/igorrochap/syl/pull/141),
  [`2b6f2f8`](https://github.com/igorrochap/syl/commit/2b6f2f8262103476077f34224c055bb455b48991))


## v1.26.0 (2026-09-02)

### Features

- **tracker**: Add GitLab issue tracker support ([#133](https://github.com/igorrochap/syl/pull/133),
  [`bf3c26a`](https://github.com/igorrochap/syl/commit/bf3c26ad18165fb1744a66f9a6b61652927d6468))

- **tracker**: Add GitLab support for issues and reviews
  ([#133](https://github.com/igorrochap/syl/pull/133),
  [`bf3c26a`](https://github.com/igorrochap/syl/commit/bf3c26ad18165fb1744a66f9a6b61652927d6468))

- **tracker**: Add support for GitLab issue tracking and reviews
  ([#133](https://github.com/igorrochap/syl/pull/133),
  [`bf3c26a`](https://github.com/igorrochap/syl/commit/bf3c26ad18165fb1744a66f9a6b61652927d6468))

### Refactoring

- **config**: Generalize remote tracker support ([#133](https://github.com/igorrochap/syl/pull/133),
  [`bf3c26a`](https://github.com/igorrochap/syl/commit/bf3c26ad18165fb1744a66f9a6b61652927d6468))


## v1.25.0 (2026-09-01)

### Features

- **cli**: Add --context flag to implement command
  ([#126](https://github.com/igorrochap/syl/pull/126),
  [`7e9a508`](https://github.com/igorrochap/syl/commit/7e9a50882d91b176c7637bea99b977ddc778bdc1))

- **cli**: Add --context flag to review command ([#126](https://github.com/igorrochap/syl/pull/126),
  [`7e9a508`](https://github.com/igorrochap/syl/commit/7e9a50882d91b176c7637bea99b977ddc778bdc1))

- **cli**: Add role-specific context flags for runs
  ([#126](https://github.com/igorrochap/syl/pull/126),
  [`7e9a508`](https://github.com/igorrochap/syl/commit/7e9a50882d91b176c7637bea99b977ddc778bdc1))

- **cli**: Add separate reviewer context flag ([#126](https://github.com/igorrochap/syl/pull/126),
  [`7e9a508`](https://github.com/igorrochap/syl/commit/7e9a50882d91b176c7637bea99b977ddc778bdc1))

- **cli**: Record and display role contexts in run metadata
  ([#126](https://github.com/igorrochap/syl/pull/126),
  [`7e9a508`](https://github.com/igorrochap/syl/commit/7e9a50882d91b176c7637bea99b977ddc778bdc1))


## v1.24.0 (2026-08-31)

### Features

- **docs**: Standardize agent skill specifications
  ([#117](https://github.com/igorrochap/syl/pull/117),
  [`a560cac`](https://github.com/igorrochap/syl/commit/a560cacdde8a70677a9ef276d176008f900d2edf))


## v1.23.0 (2026-08-31)

### Bug Fixes

- **ci**: Ignore test files in coverage gate ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **ci**: Resolve incorrect style check base reference
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

### Chores

- **arch**: Enforce architectural dependencies via depguard
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **ci**: Move quality gate to dedicated workflow
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **ci**: Update release token secret ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

### Documentation

- **readme**: Document the main branch merge rules
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

### Features

- **ci**: Add golangci-lint to quality gate ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **ci**: Implement comprehensive quality and architecture gates
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **ci**: Implement coverage gate for changed code
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **quality**: Add configurable base ref for gates
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **scripts**: Implement cyclomatic complexity gate
  ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))

- **scripts**: Implement quality gate logic ([#115](https://github.com/igorrochap/syl/pull/115),
  [`e0df63c`](https://github.com/igorrochap/syl/commit/e0df63cd12b554aee74ce160f536de7c1284a04c))


## v1.22.0 (2026-08-28)

### Features

- **cli**: Add quality gate script to init ([#106](https://github.com/igorrochap/syl/pull/106),
  [`d8002f4`](https://github.com/igorrochap/syl/commit/d8002f4b61334745a38f829882a92725d3892a31))

- **cli, skills**: Integrate automated code-quality standards
  ([#106](https://github.com/igorrochap/syl/pull/106),
  [`d8002f4`](https://github.com/igorrochap/syl/commit/d8002f4b61334745a38f829882a92725d3892a31))

- **skills**: Add code-quality skill ([#106](https://github.com/igorrochap/syl/pull/106),
  [`d8002f4`](https://github.com/igorrochap/syl/commit/d8002f4b61334745a38f829882a92725d3892a31))

- **skills**: Integrate code-quality standards into workflow
  ([#106](https://github.com/igorrochap/syl/pull/106),
  [`d8002f4`](https://github.com/igorrochap/syl/commit/d8002f4b61334745a38f829882a92725d3892a31))


## v1.21.0 (2026-08-27)

### Features

- **notify**: Include project and branch in notifications
  ([#92](https://github.com/igorrochap/syl/pull/92),
  [`ce800c6`](https://github.com/igorrochap/syl/commit/ce800c635a87e2e2199993c1ce6161679da9453b))


## v1.20.0 (2026-08-27)

### Bug Fixes

- **ci**: Pin GitPython version to 3.1.59
  ([`d5be78d`](https://github.com/igorrochap/syl/commit/d5be78dff13f2fb3d4d4f007d553792bf067938e))

### Features

- **worktree**: Add setup hook for dependency provisioning
  ([#89](https://github.com/igorrochap/syl/pull/89),
  [`ae0fa65`](https://github.com/igorrochap/syl/commit/ae0fa65b0be5e4080b8b8a26d1edb05dda3a8955))

- **worktree**: Allow copying additional artifacts
  ([#90](https://github.com/igorrochap/syl/pull/90),
  [`44c82c6`](https://github.com/igorrochap/syl/commit/44c82c6d97d87eba9e421eba43e98c005c8faaa4))


## v1.19.0 (2026-08-25)

### Documentation

- **architecture**: Document worktree and root concepts
  ([#86](https://github.com/igorrochap/syl/pull/86),
  [`073467e`](https://github.com/igorrochap/syl/commit/073467e17c0728905c8e3d87afb1e2ce58f728c8))

### Features

- **cli**: Add --worktree support to implement command
  ([#86](https://github.com/igorrochap/syl/pull/86),
  [`073467e`](https://github.com/igorrochap/syl/commit/073467e17c0728905c8e3d87afb1e2ce58f728c8))

- **cli**: Implement git worktree support for task execution
  ([#86](https://github.com/igorrochap/syl/pull/86),
  [`073467e`](https://github.com/igorrochap/syl/commit/073467e17c0728905c8e3d87afb1e2ce58f728c8))

- **orchestration**: Add worktree provisioning support
  ([#86](https://github.com/igorrochap/syl/pull/86),
  [`073467e`](https://github.com/igorrochap/syl/commit/073467e17c0728905c8e3d87afb1e2ce58f728c8))

### Refactoring

- **cli**: Decouple origin and working directories
  ([#84](https://github.com/igorrochap/syl/pull/84),
  [`3e9a17b`](https://github.com/igorrochap/syl/commit/3e9a17bde961326dd14cd61cd9abe3d688fb9d0f))


## v1.18.1 (2026-08-24)

### Bug Fixes

- **updater**: Handle non-string fields in GitHub release response
  ([`0bc0608`](https://github.com/igorrochap/syl/commit/0bc060869b8dacfaf0f688f3cbbc5a14de01e802))


## v1.18.0 (2026-08-24)

### Bug Fixes

- **harness**: Ensure PTY exits upon detecting verdict
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

- **test**: Resolve CI flakes by localizing test file access
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

### Documentation

- **architecture**: Add ADR for pty-based Claude transport
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

### Features

- **cli**: Add --pty flag for terminal-based reviews
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

- **cli**: Implement PTY-based terminal session transport
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

- **cli**: Support PTY transcript usage tracking ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

- **harness**: Implement PTY session resumption ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

### Refactoring

- **cli**: Remove headless Claude harness and --pty flag
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))

- **transcript**: Extract Claude transcript reading logic
  ([#79](https://github.com/igorrochap/syl/pull/79),
  [`9cee446`](https://github.com/igorrochap/syl/commit/9cee446185d2c2867261bb136c871e0f2c52fb2b))


## v1.17.1 (2026-08-20)

### Bug Fixes

- **usage**: Record review usage during standalone execution
  ([#68](https://github.com/igorrochap/syl/pull/68),
  [`107f036`](https://github.com/igorrochap/syl/commit/107f03696bf6aca1aff85db1aa0dbb28eaec6239))


## v1.17.0 (2026-08-20)

### Features

- **cli**: Implement usage recomputation from transcripts
  ([#66](https://github.com/igorrochap/syl/pull/66),
  [`0cec706`](https://github.com/igorrochap/syl/commit/0cec706bc2277dc27b0cc22d89a047f33443c51b))


## v1.16.0 (2026-08-20)

### Features

- **cli**: Add token usage tracking for Codex harness
  ([#65](https://github.com/igorrochap/syl/pull/65),
  [`2609c3c`](https://github.com/igorrochap/syl/commit/2609c3c80ec78b0c9b63e44874180aa81cdea9ef))


## v1.15.0 (2026-08-20)

### Features

- **cli**: Add command to inspect token usage ([#64](https://github.com/igorrochap/syl/pull/64),
  [`24de42f`](https://github.com/igorrochap/syl/commit/24de42fd248f85f1563b8a6448616defd3b7d56e))


## v1.14.0 (2026-08-20)

### Features

- **cli**: Add self-update command ([#60](https://github.com/igorrochap/syl/pull/60),
  [`21a2ced`](https://github.com/igorrochap/syl/commit/21a2ced55718835a0b89d1d49ad23a5ced63697a))


## v1.13.0 (2026-08-20)

### Features

- **orchestration**: Support custom branch name suggestions
  ([#59](https://github.com/igorrochap/syl/pull/59),
  [`27eb0a7`](https://github.com/igorrochap/syl/commit/27eb0a789a1dc2b2f3c08316628d95109679eb0e))


## v1.12.0 (2026-08-20)

### Features

- **cli**: Add version command and build metadata ([#58](https://github.com/igorrochap/syl/pull/58),
  [`1d7b4c4`](https://github.com/igorrochap/syl/commit/1d7b4c411f984f712f5807d28c7b91c59fe61ac6))


## v1.11.0 (2026-08-19)

### Chores

- **config**: Update harness model and effort settings
  ([#55](https://github.com/igorrochap/syl/pull/55),
  [`2acd8fe`](https://github.com/igorrochap/syl/commit/2acd8fed993ca75c3128b8cbdfc53e7a35a22d47))

- **deps**: Changes implementer model and effort ([#55](https://github.com/igorrochap/syl/pull/55),
  [`2acd8fe`](https://github.com/igorrochap/syl/commit/2acd8fed993ca75c3128b8cbdfc53e7a35a22d47))

### Documentation

- **review**: Clarify coordinator contract and workflow
  ([`bab9c26`](https://github.com/igorrochap/syl/commit/bab9c2606bcb27ab6da36e5830da2686d77cb24a))

### Features

- **cli**: Implement skill synchronization ([#55](https://github.com/igorrochap/syl/pull/55),
  [`2acd8fe`](https://github.com/igorrochap/syl/commit/2acd8fed993ca75c3128b8cbdfc53e7a35a22d47))


## v1.10.0 (2026-08-19)

### Chores

- **config**: Update harness model and effort settings
  ([#54](https://github.com/igorrochap/syl/pull/54),
  [`6437a4f`](https://github.com/igorrochap/syl/commit/6437a4f78d9e86babe3f186a71a2d6bf7eea6d28))

### Documentation

- **review**: Clarify coordinator contract in skill guide
  ([#53](https://github.com/igorrochap/syl/pull/53),
  [`ec3ae0f`](https://github.com/igorrochap/syl/commit/ec3ae0fb00342bcba6deccf4602873e352c1c3b7))

### Features

- **cli**: Implement interactive planning workflow
  ([#54](https://github.com/igorrochap/syl/pull/54),
  [`6437a4f`](https://github.com/igorrochap/syl/commit/6437a4f78d9e86babe3f186a71a2d6bf7eea6d28))


## v1.9.1 (2026-08-19)

### Bug Fixes

- **orchestration**: Include untracked files in review diff
  ([#52](https://github.com/igorrochap/syl/pull/52),
  [`ee821be`](https://github.com/igorrochap/syl/commit/ee821bee6283cd7e5cfcee54c1cb86ca4ff1f1d5))

### Refactoring

- **orchestration**: Abstract run artifacts into recorder
  ([#47](https://github.com/igorrochap/syl/pull/47),
  [`3436efa`](https://github.com/igorrochap/syl/commit/3436efac24a49d1b33f2df2804192f41b67e907f))

- **orchestration**: Centralize prompt templates ([#48](https://github.com/igorrochap/syl/pull/48),
  [`b7c65f0`](https://github.com/igorrochap/syl/commit/b7c65f0266535369e65f0724ed0fb0e99e1e21a0))

- **orchestration**: Extract presentation logic ([#46](https://github.com/igorrochap/syl/pull/46),
  [`3d04f4f`](https://github.com/igorrochap/syl/commit/3d04f4f54febf027cad50afb56c2518c773f7f73))

- **orchestration**: Move branch naming logic to dedicated file
  ([#49](https://github.com/igorrochap/syl/pull/49),
  [`7cd9cc8`](https://github.com/igorrochap/syl/commit/7cd9cc80d3b9ef22e42ced91c8b3734e1b233853))


## v1.9.0 (2026-08-19)

### Features

- **cli**: Support bare numbers for issue references
  ([`a795092`](https://github.com/igorrochap/syl/commit/a79509261cb5ae43bbfc561a21b6220d1e530e7c))


## v1.8.0 (2026-08-18)

### Features

- **orchestration**: Support resuming reviewer sessions
  ([#45](https://github.com/igorrochap/syl/pull/45),
  [`9b0432b`](https://github.com/igorrochap/syl/commit/9b0432ba5504c09715cae0ec7f3702cdbff03509))


## v1.7.1 (2026-08-18)

### Bug Fixes

- **orchestration**: Deduplicate session IDs during recording
  ([#44](https://github.com/igorrochap/syl/pull/44),
  [`1a29b9e`](https://github.com/igorrochap/syl/commit/1a29b9e28d8183920acb699e4be2d7d08a808262))


## v1.7.0 (2026-08-18)

### Features

- **config**: Add MCP configuration support for roles
  ([#43](https://github.com/igorrochap/syl/pull/43),
  [`49928df`](https://github.com/igorrochap/syl/commit/49928dfdb0a19f2fd8cafc3143cf29b7182e1ad9))


## v1.6.0 (2026-08-18)

### Documentation

- **code-review**: Clarify coordinator responsibilities
  ([`b4b2633`](https://github.com/igorrochap/syl/commit/b4b2633d0c54930a265952e1542bc230b85f9b91))

### Features

- **review**: Precompute authoritative diff for reviews
  ([#42](https://github.com/igorrochap/syl/pull/42),
  [`36374db`](https://github.com/igorrochap/syl/commit/36374db9a04819e060588544951b9f452d85f4f8))

### Refactoring

- **orchestration**: Optimize review verdict handling
  ([`8ad2fa7`](https://github.com/igorrochap/syl/commit/8ad2fa7853088aefa3868281db845a55d000e620))


## v1.5.0 (2026-08-18)

### Chores

- **config**: Initialize syl project configuration
  ([#35](https://github.com/igorrochap/syl/pull/35),
  [`659e324`](https://github.com/igorrochap/syl/commit/659e3241232fbbb876e33599d2000088df9144cc))

### Features

- **orchestration**: Improve harness question interface
  ([#35](https://github.com/igorrochap/syl/pull/35),
  [`659e324`](https://github.com/igorrochap/syl/commit/659e3241232fbbb876e33599d2000088df9144cc))


## v1.4.1 (2026-08-18)

### Features

- **cli**: Add activity spinner for quiet mode
  ([`bf070ee`](https://github.com/igorrochap/rig/commit/bf070ee1ee6e9ae48cbfd7f461adfac4d239dd71))


## v1.3.0 (2026-08-17)

### Features

- **cli**: Add quiet mode for command output ([#34](https://github.com/igorrochap/rig/pull/34),
  [`574cd8b`](https://github.com/igorrochap/rig/commit/574cd8bc2551254c5f91ca78d7b368b111c8a2cd))


## v1.2.0 (2026-08-17)

### Features

- **cli**: Display identification banners for commands
  ([#33](https://github.com/igorrochap/rig/pull/33),
  [`838e240`](https://github.com/igorrochap/rig/commit/838e24008f5e6b4b02d7e96fbbc82c0483566e5e))


## v1.1.2 (2026-08-17)

### Bug Fixes

- **review**: Improve verdict parsing and error handling
  ([#32](https://github.com/igorrochap/rig/pull/32),
  [`acc0f22`](https://github.com/igorrochap/rig/commit/acc0f22bf182fcbb8b73bfa12ae26987a70edd5c))


## v1.1.1 (2026-08-17)

### Bug Fixes

- **orchestration**: Handle duplicated assistant output in stream
  ([#31](https://github.com/igorrochap/rig/pull/31),
  [`8897df9`](https://github.com/igorrochap/rig/commit/8897df903fa75a0eeaa64203d1c7b784b20776ae))


## v1.1.0 (2026-08-17)

### Bug Fixes

- **claude**: Enable verbose logging for requests ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

- **config**: Enforce claude- prefix for claude models
  ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

### Documentation

- **skills**: Update review documentation and process
  ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

- **workflow**: Remove redundant branch naming instructions
  ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

### Features

- **cli**: Improve orchestration streaming and model configuration
  ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

- **cli**: Label orchestration output by role ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

- **orchestration**: Stream reviewer output to console
  ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))

### Refactoring

- **claude**: Unify base CLI flags ([#25](https://github.com/igorrochap/rig/pull/25),
  [`8637edd`](https://github.com/igorrochap/rig/commit/8637edd4d7801c8c715fd600ec873022ec190b1e))


## v1.0.0 (2026-08-17)

- Initial Release
