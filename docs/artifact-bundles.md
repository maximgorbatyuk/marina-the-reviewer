# Native artifact bundles

`capabilities --json` reports `reviewArtifactBundleVersion: 2` and
`reviewResumeVersion: 1`. These capabilities apply to the opt-in commands below.
The bundle uses model protocol 3 and validation policy 2. The
[native result](review-result.md) is independent of the bundle's storage format.

```sh
marinadoreview review --repo ./objects.git \
  --base-sha BASE --start-sha START --head-sha HEAD \
  --config provider.json --no-fallback --system-prompt-file policy.txt \
  --task-file task.json --artifacts-dir ./review-bundle \
  --output ./review-result.json
marinadoreview archive --artifacts-dir ./review-bundle
marinadoreview archive --artifacts-dir ./review-bundle --export-dir ./exported-bundle
```

The first command performs preparation, analysis, planning, inference, validation
and aggregation in one process. It writes `bundle.json`, `invocation.json`,
a physical `plan.json`, immutable `content/` parts and private `execution/`
checkpoints. Read `review-result.json` for `staticFindings`, `aiFindings`,
and stage coverage. Omit `--output` to read the same native `ReviewResult`
from stdout. Read `review-bundle/bundle.json` for the manifest and content
references. `archive --artifacts-dir` prints that manifest. Standard error
contains safe phase records with wall and CPU times.

## Local analysis

A new bundle defaults to `--mode all`. It saves the local report and selected
policy before resolving an AI provider. The policy comes from
`.marinadoreview/config.toml` in the invocation's working directory, with defaults
for omitted settings. Use `--mode ai` to skip local checks. Bundles without a
stored `mode` resume as AI bundles.

`--mode static` finishes after the local stage. In `all` mode,
`--stop-before-ai-on warning|error|critical` stops the review if the saved report
has a finding at or above the threshold. These runs write a snapshot, a static
stage and a `StaticReviewArchive` without creating a plan or execution journal.
`archive --artifacts-dir` reads this archive offline and `--export-dir` copies the
bundle and content parts. The result contains `staticFindings`. The archive at
`--archive-output` provides `staticRef` for the saved local stage. A complete
stop exits with code 10. A partial local report exits with code 3.

A saved static stage binds the source, effective policy, report and decision to
the first invocation. A resume verifies the saved stage against its source
snapshot and uses it even if the working directory configuration has changed.
When the decision permits AI, the bundle separately records the provider inputs
and links the static stage from the execution plan. A routing or execution error
after the local stage leaves the report available in the bundle and publishes the
local findings in the result and any requested HTML report.
Provider prompts continue to use the regular review input.

## Identity and resume

The command requires all three pinned commit IDs. Every committed bundle has one
canonical invocation metadata file named `invocation.json`. Its exact bytes
hash to `invocationSha256` in `bundle.json`. The file records the latest
committed stage:

- Static metadata uses JSON version 1. It records the mode, repository path
  hash, pinned commits, static stage digest and resource policy. This applies
  to `static` mode and to `all` before AI is committed, including stops
  triggered by `--stop-before-ai-on`. The stage in `entries.static` holds
  the report, effective policy and stop decision.
- AI metadata uses JSON version 2. It binds the resolved repository path,
  pinned commits, exact policy and task hashes, normalized provider and
  routing settings, and resource policy. In `all`, the AI metadata replaces
  the static invocation metadata, and `aiInvocationSha256` contains the
  same digest as `invocationSha256`. The report remains in `entries.static`
  and the AI result is in `entries.result`.

Repeating the command with different AI inputs is rejected before HTTP.
Credential values are excluded from the fingerprint and artifacts. Rotation
of a referenced credential is allowed. Literal `--api-key` is not accepted
in bundle mode.

The same bundle reuses its saved plan and native run/pass IDs. A snapshot without
a plan can continue planning only when no execution checkpoint exists. An absent
or damaged dependency does not trigger a new preparation or inference operation.
A persisted `running` fence without its journal is an unknown outcome and blocks
automatic inference. An in-flight or interrupted request is exported as unknown
and is never resent by resume. Completed `all` and `static` results remain
readable after the execution deadline, without another HTTP request.

The private root writer lock covers the full command and is separate from the
execution journal lock. Keep `bundle.json`, `invocation.json`, `content/` and
any `plan.json` and `execution/` created for AI execution. A public export
copies the canonical invocation file, the physical plan when present, and the
content parts referenced by its artifacts. It can be read, validated and exported
offline without the original private state. A completed public bundle cannot
cause a new inference when read with `review`. On resume, older bundles with
`ai-invocation.json` are migrated after verifying their saved fingerprint.
Older public exports that omitted the AI fingerprint can still be archived
offline.

## Public wire contract

`bundle.json` has kind `ReviewArtifactBundle`, schema version 2, producer and
compatibility metadata, invocation hash, native IDs, the three source SHAs,
selection version, semantic plan hash, physical plan-file SHA-256, status,
first-invocation time, deadline and resource policy. Optional `exporter` identifies
an offline export; the original producer and native result producer are retained.
Its `entries` map uses the keys `snapshot`, `document`, `plan`, `result`, `static`
and `archive`. A static bundle records `mode`, `staticDigest` and
`repositorySha256`. An allowed AI run also records `aiInvocationSha256` after
committing its provider inputs. Later entries can be absent when an earlier phase
fails.

Each entry is a content reference:

```json
{
  "sha256": "SHA256_OF_ALL_UNCOMPRESSED_BYTES",
  "byteLength": 12345,
  "parts": [
    {
      "sha256": "SHA256_OF_PART_BYTES",
      "byteLength": 12345,
      "file": "content/SHA256_OF_PART_BYTES.bin"
    }
  ]
}
```

Concatenate the parts in order. Check each exact length and digest and then the
total length and digest. Part paths must have exactly the form above. Files and
directories must be private, owned and regular; symbolic links are rejected.
Parts contain raw bytes, not separately valid JSON documents. A UTF-8 character
or JSON token can cross a part boundary. The empty byte sequence has no parts and
the SHA-256 of an empty input.

The resolved entries are:

| Entry | Content |
| --- | --- |
| `snapshot` | Existing version 1 `ReviewSnapshot`, including full source files |
| `document` | Existing version 1 `ReviewDocument`, with one full graph and all retained source context |
| `plan` | Version 2 `ReviewPlan`; `documentRef` and prepared-batch references replace copies |
| `result` | Stored AI result with the complete aggregate and candidate audit |
| `static` | Local report, effective policy, saved decision and their digest |
| `archive` | Version 2 `ReviewExecutionArchive`, or `StaticReviewArchive` when the decision ends the review locally |

Plans and execution archives from `all` mode include `staticRef` for the same
local stage. A combined execution archive reports the AI execution in
`status` and the overall review in `reviewStatus`. For example, complete AI
execution with incomplete static coverage produces `status: "complete"` and
`reviewStatus: "partial"`. Older archives retain their stored bytes. When a
verified bundle is read, the CLI can derive its overall status from the stored
static stage and execution evidence. The manifest and native result carry
the overall status. `StaticReviewArchive` includes the local decision, source
and timing metadata, and `staticRef`.

The stored static report records each new finding's `publication` decision
before the static stage digest is calculated. It carries `inlineEligible` and,
for suppressed diagnostics, `suppressionReason`. Resuming or recovering a
bundle uses the saved policy and publication decisions. Earlier reports omit
`publication`, keep their original digest and emit `review: null` for those
findings in the native result.

For a string literal recommendation, the stored finding can include
`stringDuplicateAnchor` when the measured group's companion differs from the
recommendation's related locations. Local grouping uses that anchor. The native
review result uses the related locations established for the recommendation.

A plan's prepared batches are references to `ReviewPreparedBatch` version 2. Each
contains `documentSha256` and `batch`, where the existing prepared batch retains
empty graph arrays and the full graph SHA. The reader checks the document hash,
source SHAs, manifest and graph identity before it restores the runtime graph.
The model's projected user prompt and input hash remain unchanged by this storage
encoding.

Archive works retain `workId`, parent/role, `preparedRef`, optional `resultRef`,
failure, superseded/in-flight state and recovery counters. Attempt metadata keeps
request ID, phase/number, provider/model, usage, finish reason, timing, code and
unknown status. `systemPromptRef`, `userPromptRef`, `schemaRef`,
`requestPayloadRef`, `responsePayloadRef` and `rawOutputRef` hold the corresponding
exact safe-redacted bytes. A diagnostic can have `rawResponseRef`. The `outputs`
array holds `{workId, attempt, outputRef}` for the normalized JSON used by native
validation, separately from the original model text. Equal byte contents share
parts; different representations remain distinct. Invalid model text stays text.

`planFileSha256` hashes the exact saved public `plan.json` bytes. `planHash` uses
SHA-256 of `review-plan-v2\n` followed by Go's compact JSON encoding of the version
2 plan. It is not the version 1 semantic hash or the model request input hash.
Resume does not rewrite a version 1 plan as version 2.

The generated [bundle schema](../schemas/review-artifact-bundle-v2.schema.json),
[plan schema](../schemas/review-plan-v2.schema.json),
[prepared-batch schema](../schemas/review-prepared-batch-v2.schema.json) and
[execution archive schema](../schemas/review-execution-archive-v2.schema.json)
describe AI artifacts. The
[static archive schema](../schemas/static-bundle-archive-v2.schema.json) describes
the local archive. See also the [stored AI result](../schemas/bundle-ai-result.schema.json)
and [stored static report](../schemas/bundle-static-report.schema.json) schemas.
Source ownership, content integrity and semantic validation remain runtime checks.

## Resource policy

| Review flag | Default | Meaning |
| --- | ---: | --- |
| `--max-bundle-unique-bytes` | 1073741824 | Total unique bytes in immutable content parts |
| `--max-bundle-parts` | 4096 | Maximum unique content parts and parts in one reference |
| `--deadline-seconds` | 3600 | Total deadline from the first invocation, including CPU phases and unfinished work on resume |

These values are part of the saved invocation. `archive --artifacts-dir` uses the
saved policy without provider configuration. Each part has a fixed 4 MiB codec
bound; a logical document can cross the old 64/128 MiB file boundaries. Runtime
objects, model context/output tokens and the private metadata journal have their
own validation and resource checks. A storage limit does not remove source,
graph, coverage or audit fields. Errors name the phase, resource and actual and
allowed values. Existing outputs and committed checkpoints are retained on
failure. Unknown results require inspection and an explicit new run if another
paid request is wanted.
