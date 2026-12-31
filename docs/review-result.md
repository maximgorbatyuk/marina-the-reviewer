# Native review result

`review` and `run` publish one [`ReviewResult` schema](../schemas/review-result.schema.json).
This includes offline review, AI review, combined review and review with
`--artifacts-dir`. `review` defaults to `all`. `run` takes its mode from
its saved plan. Use `--output FILE` for a file or `--output -` for stdout.
The document has no format version and there is no output format selector.

## Document fields

| Field | Meaning |
| --- | --- |
| `kind` | Always `ReviewResult`. |
| `mode` | `static`, `ai` or `all`. |
| `status` | Overall outcome. Inspect the stages for their individual outcomes and use the process exit code for automation. |
| `producer` | Binary `name`, `version` and `commit`. A development build can report `unknown` for its commit. |
| `revision` | Pinned `baseSha`, `startSha`, `headSha` and `manifestSha256`. Individual unavailable values are null. The object is null if all four are unavailable. |
| `static` | Static metadata or null when the stage did not run. |
| `ai` | AI metadata or null when there is no AI result. |
| `aiReason` | An available reason such as `stopped_before_ai`, `provider_configuration_failed` or `canceled`, otherwise null. |
| `staticFindings` | Findings from the static stage. |
| `aiFindings` | Accepted AI findings. |
| `securityFindings` | Reserved for security findings. This is currently an empty array. |
| `securityCoverage` | Security coverage summary. It currently reports `skipped`, reasons `["not_configured"]`, `checkedCount: 0`, and `skippedCount: null`. |

Static metadata holds the stage `status` and `reason`. `policyApplied`
records whether the stage used the effective `policy` identified by
`policySha256`. `context` describes supplemental source, `analyzers` lists
the active checks, and `checkedFiles` counts the files checked. Per-file
`coverage` records the path, language, status, reason and rule coverage.
Rule coverage records the rule ID, status, reason and whether evidence was limited.
An optional `limitations` array describes individual missing facts. Each
entry has a `reason` and can include `revision`, `path`, `symbol`,
`line` and `dependency`. A `violation` can carry limitations when
the analyzer proves a finding and still lacks part of the rule's evidence.

Consumers migrating from 0.4.2 can continue reading the primary rule
`reason`. Update strict validators to the published schema before reading
results with `limitations`. The array can be absent in saved reports. For a
confirmed type metric lower bound, read the finding message and coverage.
The finding's exact `head` measurement and `delta` are null.

AI metadata holds the `compatibility` digests for the AI protocol and
validator, the `runId` and `passId`, the AI stage's `status`, the recorded
request `attempts` and the aggregate `result`. The aggregate contains
strengths, limitations, completeness, checked block IDs, unconfirmed
dependencies, validation metadata, the candidate audit, claims, evidence
corrections, dependency rejections, witnesses and duplicate rejections.
The findings themselves are in `aiFindings`. Candidate audit output retains
the model item and the associated validation decision.

Security coverage statuses are `complete`, `partial`, `skipped`, `failed`
and `timeout`. Each reason is a string. Both counters are nonnegative
integers or null when the count is unavailable.

## Finding fields

All three arrays use the same closed `Finding` schema. A finding stays in
its source array even when location, evidence or identity is unavailable.
Similar findings from different sources are independent.

| Field | Meaning |
| --- | --- |
| `source` | `static`, `ai` or `security`, matching the array. |
| `id` | Finding identifier assigned by the source, or null. |
| `ruleId` | Identifier of the rule or detector, or null. |
| `language` | Known language, or null. |
| `severity` | `info`, `warning`, `error`, `critical` or null. AI levels 1, 2 and 3 mean warning, error and critical. The future Trivy mappings are LOW → info, MEDIUM → warning, HIGH → error, CRITICAL → critical. |
| `confidence` | Supplied confidence from 0 to 1, or null. |
| `title`, `message` | Safe short title and explanation. Each can be null. |
| `fingerprint` | Stable value supplied by the source, or null. |
| `location` | Primary `path`, `base` position, `head` position and `related` positions, or null. A path can be known when its range is null. |
| `symbol` | `name`, `declaringType` and declaration `range`, each nullable, or a null symbol object. |
| `measurement` | Numeric `base`, `head` and `delta`, and a `threshold` with `kind` and integer `value`. Unknown values are null, including the entire measurement or threshold when unavailable. |
| `review` | Recorded `runId`, `passId`, `chunkId`, `inlineSuppressionReason`, numeric `purpose` and boolean `inlineEligible`, or null. Each field can be null. |
| `evidence` | Accepted evidence items with nullable `blockId`, `quote` and `position`. A redacted quote is null. |
| `security` | Security-specific attributes. For static and AI findings this field is null. |

A position has nullable `revision` (`base` or `head`), `path` and
`range`. Its four nullable integers are `startLine`, `startColumn`,
`endLine` and `endColumn`. Coordinates start at 1 and the end of a
complete range is exclusive. A single AI line fills only `startLine`. An
AI evidence span ending on line 7 includes line 7 and is encoded with
`endLine: 8`. Unknown columns stay null.

New static findings use the existing `review` object. A recommendation
sets `inlineEligible` to `true` and `inlineSuppressionReason` to `null`.
A local diagnostic sets `inlineEligible` to `false` and includes a reason
such as `low_actionability`, `unchanged_target`, `moved_only`,
`duplicate_cause` or `unverified_evidence`. Static findings set `runId`,
`passId`, `chunkId` and `purpose` to `null`. Legacy saved findings without
a publication decision still emit `review: null`.

The reserved security object has nullable strings `category`, `change` and
`originalSeverity`, string arrays `detectors` and `cweIds`, an
`advisories` array, and nullable `component` and `artifact` objects.
`component` contains nullable `ecosystem`, `name`, `purl`, `version` and
`provenance`. `artifact` contains nullable `kind`, `digest`, `platform`,
`distribution` and `distributionVersion`.

Each advisory has nullable `id`, `publisher`, `snapshotId`, `status`,
`type`, `affectedRange` and `fixedVersion`. Its `aliases`, `related`,
`upstream` and `links` are string arrays. It carries a `ratings` array and
nullable `kev`.
A rating has nullable `source`, `version`, `vector` and numeric `score`.
`kev` contains nullable `listed` (boolean), `listedAt` and `snapshotDate`
(strings). See the [synthetic security test fixture](../internal/reviewoutput/testdata/security-finding.json)
for a complete example with advisory details.

## Migrate a consumer

Validate stdout and `--output` documents against the unified schema and
migrate the finding decoder to the shared `Finding` object.

| Previous path | Current path |
| --- | --- |
| `StaticReviewResult.findings` | `staticFindings` |
| `CombinedReviewResult.static.findings` | `staticFindings` |
| `ReviewResult.result.findings` | `aiFindings` |
| `CombinedReviewResult.ai.result.findings` | `aiFindings` |
| Static metadata | `static` |
| AI run IDs, attempts and aggregate audit | `ai.runId`, `ai.passId`, `ai.attempts`, `ai.result` |
| Static source commit IDs and manifest digest | `revision` |
| Bundle manifest on stdout or result reference in `--output` | Read `bundle.json` inside the artifact directory and follow its `entries`. |

Treat `null` as unknown or inapplicable. Treat `[]` as an empty collection.
In JavaScript, for example, `result.ai === null` checks whether an AI result
exists, while `result.aiFindings.length === 0` checks whether that array has
any findings. Use `finding.measurement?.base ?? null` to keep an actual zero.
Use `finding.review?.inlineEligible ?? null` to keep an actual false.
A publishing consumer should check `review.inlineEligible` and then resolve
the supplied position against the pinned diff. Keep an explicitly suppressed
static finding available for local diagnostics and omit it from author-facing
discussions and summaries. A null review on a legacy finding has no recorded
publication decision.
If a review fails before it has a result to publish, inspect the exit code and
stderr.

To check an installed CLI before starting a review, read `nativeReviewResult`
from its capabilities. The `modes` array lists the modes that use the single
native result contract.

```sh
marinadoreview capabilities --json | jq '.nativeReviewResult'
```

Read the overall `status` alongside `static.status`, `static.coverage`, and
`ai.result.isComplete` where available. For example, a combined run can
retain static findings after `aiReason` reports a stop before AI.

Use `compat export --input result.json --output marina-result.json` for the
Marina exchange protocol. The converter reads the AI aggregate and findings.
It reports an error if required data cannot be reconstructed, such as a
required evidence quote that was redacted. It continues to read earlier
supported inputs. Clients that previously requested a format at review,
run, plan or validation time can publish their result or artifact first and
then invoke the converter.

## Examples

A complete static-only result from a pinned change to an unsupported file.

```json
{
  "kind": "ReviewResult",
  "mode": "static",
  "status": "skipped",
  "producer": {
    "name": "marinadoreview",
    "version": "dev",
    "commit": "unknown"
  },
  "revision": {
    "baseSha": "3c6b3798491b7105c856ca96c196df7c80f0839a",
    "startSha": "3c6b3798491b7105c856ca96c196df7c80f0839a",
    "headSha": "ffa0f667d1a1ff779ffa22e383acf5c02dc62ba0",
    "manifestSha256": "bf0d8990ff31afe3a106463e788891f15496396dfea63788ab42850e8f6108a4"
  },
  "static": {
    "status": "skipped",
    "reason": "unsupported_language",
    "policyApplied": false,
    "policy": null,
    "policySha256": null,
    "context": null,
    "analyzers": [],
    "checkedFiles": 0,
    "coverage": [
      {
        "path": "notes.txt",
        "language": null,
        "status": "skipped",
        "reason": "unsupported_language",
        "rules": []
      }
    ]
  },
  "ai": null,
  "aiReason": null,
  "staticFindings": [],
  "aiFindings": [],
  "securityFindings": [],
  "securityCoverage": {
    "status": "skipped",
    "reasons": [
      "not_configured"
    ],
    "checkedCount": 0,
    "skippedCount": null
  }
}
```

### Static finding

A line-length finding from a local static review.

```json
{
  "source": "static",
  "id": null,
  "ruleId": "MAX_LINE_LENGTH",
  "language": "go",
  "severity": "warning",
  "confidence": null,
  "title": null,
  "message": "Line exceeds the maximum length",
  "fingerprint": null,
  "location": {
    "path": "main.go",
    "base": null,
    "head": {
      "revision": "head",
      "path": "main.go",
      "range": {
        "startLine": 2,
        "startColumn": 39,
        "endLine": 2,
        "endColumn": 51
      }
    },
    "related": []
  },
  "symbol": null,
  "measurement": {
    "base": 14,
    "head": 50,
    "delta": 36,
    "threshold": {
      "kind": "maximum",
      "value": 38
    }
  },
  "review": {
    "runId": null,
    "passId": null,
    "chunkId": null,
    "inlineSuppressionReason": "low_actionability",
    "purpose": null,
    "inlineEligible": false
  },
  "evidence": [],
  "security": null
}
```

### AI finding

An accepted finding from a review with a local fixture provider.

```json
{
  "source": "ai",
  "id": "ee1b71a2-a9ae-5b14-311f-37f5440d7081",
  "ruleId": "BEHAVIOR",
  "language": "go",
  "severity": "error",
  "confidence": 0.9,
  "title": "Unexpected output",
  "message": "Remove the debug output.",
  "fingerprint": "89fef2cf050ec8be9f1384f8f273c87fad509eb25568af45552eef6bc6dcaf24",
  "location": {
    "path": "main.go",
    "base": {
      "revision": "base",
      "path": "main.go",
      "range": null
    },
    "head": {
      "revision": "head",
      "path": "main.go",
      "range": {
        "startLine": 2,
        "startColumn": null,
        "endLine": null,
        "endColumn": null
      }
    },
    "related": []
  },
  "symbol": null,
  "measurement": null,
  "review": {
    "runId": "e6f6f10a-701b-4b66-9e9c-ba7e2d2e8826",
    "passId": "4934063e-268c-4f94-8e09-40136872edcb",
    "chunkId": "682f637c-30c9-4a2f-a2b5-15cf2fa1f994",
    "inlineSuppressionReason": null,
    "purpose": 3,
    "inlineEligible": true
  },
  "evidence": [
    {
      "blockId": "b1",
      "quote": "func main() { println(\"unexpected-debug-output\") }",
      "position": {
        "revision": "head",
        "path": "main.go",
        "range": {
          "startLine": 2,
          "startColumn": null,
          "endLine": 3,
          "endColumn": null
        }
      }
    }
  ],
  "security": null
}
```
