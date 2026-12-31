# Changelog

## 0.4.3

- Resolve more Java and TypeScript references, Java lambda parameter types, and JSX import usage from pinned declarations and configuration.
- Compare callbacks across test edits and Java overload changes when the call site can be verified.
- Keep Java Unicode literals in the duplicate corpus and use a compact index to check more source files within the memory budget.
- Keep confirmed findings when part of a rule remains limited. Include the affected source, symbol, or dependency in coverage when available.

## 0.4.2

- Set `review.inlineEligible` for static findings with a verified changed location and a concrete local fix. Keep suppressed findings with their reason, measurements, and severity.
- Combine findings that share one verified fix and retain the related locations as evidence. Recommend fixes for supported repeated literals, duplicate call sequences and Jest Proxy factories, Java MockMvc chains, and nested ternaries.
- Exclude package and import declarations from duplicate code block checks. In Java, compare executable bodies, including initializer blocks and lambdas declared in fields.
- Show publication decisions in HTML and terminal reports. Save them in static reports and reuse them when resuming a review.

## 0.4.1

- Publish one unversioned native `ReviewResult` from review and run, including artifact-backed reviews. Static and AI findings use the same shape, with explicit nulls and empty arrays.
- Read the unified AI result in `compat export` without a format selector. Artifact consumers continue to read `bundle.json`. Native result consumers migrate to the unified schema.
- Write one `invocation.json` in every review bundle. Bind both AI invocation hashes in `all` mode to that file so Marina can import bundles with static findings.
- Preserve invocation metadata during export and resume, including reviews stopped before AI.
- Document how to read unified findings and coverage in the CLI guide and the bundled review skill.

## 0.4.0

- Run static analysis before AI in `review --mode all`, or use `--mode static` for an offline review. Set `--stop-before-ai-on` to stop at the chosen severity before provider setup.
- Check code size, complexity, duplication, formatting, and supported semantic rules for C# (including scripts), Go, Java, Rust, TypeScript, and JavaScript. Override rule settings per repository in `.marinadoreview/config.toml`.
- Compare findings against pinned Git revisions and reuse unchanged package context. Report which checks lack evidence and preserve static findings when AI execution fails.
- Show static findings alongside the diff in HTML reports. Store the static stage in review plans and bundles, and expose the overall review status in combined execution archives.
- Protect input files and private review state from output path collisions. Preserve saved artifacts when a run is interrupted or its state is missing.

## 0.3.16

- Skip retrying a batch when the model reports all expected blocks and returns one placeholder comment. Keep validated comments, record the rejection in the audit, and mark the review as partial.

## 0.3.15

- Reject empty or placeholder AI comments, request a correction, and report incomplete reviews when invalid text remains.
- Navigate directly to findings and strengths from the HTML report, see when there are no findings, and return to the top from anywhere on the page.

## 0.3.14

- Save a static HTML review report and open it in the default browser with `review --with-ui`.
- Browse changed files and validated AI comments alongside the diff. Expand review details to inspect the system prompt, models, token counts, and timings.
- Update the example agent skill to use `--with-ui` and tell the user before opening the report.

## 0.3.13

- Include the full output contract in model instructions and report validation failures with JSON paths.
- Recover failed review batches with a targeted correction, bounded splitting, or a configured fallback.
- Retain validated results and identify unchecked blocks when a review is incomplete.

## 0.3.12

- Start a review in the terminal, select the head and base branches, and read validated findings in a scrollable report.
- Follow review progress, cancel a running review, and view reasoning when the provider streams it.
- Protect configured credentials split across streaming events in the live preview and stored responses.

## 0.3.11

- Add direct Anthropic Messages API support for reviews and connection tests.
- Load every page of Anthropic models in provider setup.
- Select the target endpoint and protocol when switching from Anthropic with `--provider`. Keep saved credentials bound to their endpoint and protocol.

## 0.3.10

- Increase the default review output budget to 65,536 tokens for all providers, within the configured context window. Keep the 131,072-token default maximum for MiMo and honor explicit profile limits.

## 0.3.9

- Omit the temperature parameter for Qwen Token Plan requests that use the auto model.

## 0.3.8

- Remove database path overrides and fix statistics storage at build time.
- Keep development statistics beside the executable and production statistics in the user's application directory.

## 0.3.1

- Keep unrelated private files intact when a usage journal path is incorrect.

## 0.3.0

- Record local API token usage for reviews, retries, fallback and connection tests.
- Show provider totals for rolling 7, 30 and 90 day windows with the usage command.
- Export usage as JSON and show missing or incomplete provider counters.
- Preserve reported usage from failed responses and Groq streaming metadata.

## 0.2.0

- Open a configuration TUI when marinadoreview runs without arguments.
- Configure provider profiles, primary/fallback routing and masked API credentials.
- Load model lists, enter model IDs and test individual AI connections.
- Show configuration status, the built-in review prompt and keyboard help.
- Save config v1 atomically and preserve existing review JSON contracts.

## 0.1.1

- Publish the version set in VERSION after a push to main.
- Create immutable version tags after Linux and macOS checks.
- Reuse complete releases on retries and update Homebrew automatically.

## 0.1.0

- Prepare self-contained snapshots from pinned Git revisions.
- Analyze Java blocks/dependencies and plan source-preserving AI batches.
- Run HTTP providers with primary/fallback routing and private resume journals.
- Validate source evidence, identities, graph context, coverage and candidate audit.
- Import/export Marina v3 JSON at the recorded baseline.
- Publish macOS/Linux archives and a source-based Homebrew formula.
