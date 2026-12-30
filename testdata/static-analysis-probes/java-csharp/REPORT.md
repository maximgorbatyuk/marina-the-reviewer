# Java and C# parser prototypes

Baseline commit: 4cff73ddb016a008759a59cbea405b3f076a7cd7. Run on macOS arm64 Apple M3 Max with Go 1.27.5. All fixtures are synthetic. The Java AI analyzer runs only in a temporary checkout of that commit.

## Candidates and results

- github.com/odvcencio/gotreesitter v0.59.0, commit 8c3ce0473e006145ced23f9a0392ec68279e4c24, MIT. Packaged upstream Java e10607b45ff745f5f876bfa3e94fbcc6b44bdc11 and C# 9150f7d56bb47f1a809fa23623f1ba1413e93fa9 are MIT. go list -deps for the standalone binaries shows no other linked third-party module.
- github.com/dobbo-ca/gositter v0.2.0, commit 7a27b3093a71a93449cf633355edb0a9e0e1add7, MIT, upstream Java and C# v0.23.5, both MIT. No dependencies.
- Both preserve the declaration and condition byte spans asserted in evidence_test.go, recover after a missing initializer, and distinguish keywords in executable conditions from comments and text/interpolated strings. Java coverage includes overloads, a compact and an ordinary record constructor, nested classes, a lambda, switch expression and catch. C# coverage includes partial, overloaded constructors/methods, a property, local functions, top-level statements, an interpolated raw string, a simple declaration pattern and catch.
- Java Unicode.java contains a Unicode-escaped line terminator in a line comment. Both raw parsers accept the source and silently lose its conditional branch. Escaped.java puts Unicode escapes in keyword spelling, which both raw parsers flag as a syntax error. Oracle javac 21.0.10 compiles both and javap shows the conditional bytecode. JLS 3.2–3.3 requires translation before recognizing comments/tokens. The current v1 and v2 lexical AI paths conservatively mark both unavailable. The same current paths recognize six declarations in Example.java (ordinary constructor and overloads included), miss the compact constructor, expose no condition/lambda AST, and report no limitation for the malformed initializer in Bad.java. Preserve the AI graph. For new structural coverage, translate Unicode escapes with original-position mapping or mark this coverage unavailable explicitly.
- Both C# candidates silently attach the conditional to the relational pattern's literal. In Example.cs, they identify the ternary at [545..576) and the condition as 0. Roslyn 10.0.401's C# syntax parser identifies the ternary at [533..576) with condition number is > 0, with zero syntax errors. On Script.csx the same Roslyn parse identifies both directive kinds and has zero syntax errors. Both Go candidates report ERROR nodes for #r and #load while recovering the local function/if at their exact following offsets. Roslyn was used for parsing only and did not resolve directive arguments. Keep full C# coverage open until a parser or conservative adapter handles these cases.
- Gotreesitter strict parsing reports cancellation, deterministic node/iteration bounds, memory cap and timeout for both languages. Its ordinary Parse can return a partial tree and nil error. Also inspect retry stop status when recovery is interrupted. Gositter only has a progress-stall budget and its arena is reused across parses. It cannot establish live cancellation or a fixed memory cap with its public API.
- Standalone gotreesitter package Language() calls an environment-aware loader that can read a blob selected by GOTREESITTER_GRAMMARGEN_BLOB_DIR. Direct embedded loading in got.go bypasses that path, but materially increases measured C# and script costs. Register scanner support during init because the upstream registry maps are unguarded. Parser-core GOT_/GTS_ knobs remain active, including GTS_DISPATCHER_TRANSCRIPT and GTS_DISPATCHER_TRANSCRIPT_OUT, which can append mode-0644 parser diagnostics to an environment-selected file. The source confirms the path; ordinary runs did not invoke it. The pure-Go candidate remains conditional/open until runtime isolation as well as grammar limits are addressed. Gositter source has no comparable parser-core environment or file hooks in inspected paths.

## Measurements

Three warmed 250 ms samples with GOMAXPROCS=2, reported medians (parse only, parser reused and resulting tree released per operation). Example.java is 782 bytes, Example.cs 690 bytes, Script.csx 166 bytes.

| Parser entry | Java ns/op / B/op | C# ns/op / B/op | CSX ns/op / B/op |
| --- | ---: | ---: | ---: |
| gotreesitter language package | 34001 / 2138 | 53971 / 2562 | 59902 / 4195 |
| gotreesitter explicit blob load | 32581 / 2138 | 246128 / 7210 | 2887545 / 8600071 |
| gositter | 23323 / 12 | 29217 / 57 | 18237 / 42 |

Single lexical baseline benchmark produced Java v1 38691 ns/op and 50556 B/op, Java v2 95118 ns/op and 95992 B/op. Their work includes graph-oriented declaration results and is not equivalent to parser-only measurements.

Stripped -trimpath no-CGO standalone builds, bytes. The ordinary arm64 macOS sample executable without parsers was 1366210 bytes. The aggregate gotreesitter grammar catalog variant that calls only Java and C# was 29829138 bytes on arm64 macOS.

| Platform | gotreesitter Language() | gotreesitter explicit blob load | gositter |
| --- | ---: | ---: | ---: |
| Darwin amd64 | 13427168 | 13427248 | 7796144 |
| Darwin arm64 | 12636354 | 12636434 | 7774594 |
| Linux amd64 | 13217952 | 13217952 | 7659680 |
| Linux arm64 | 12452000 | 12452000 | 7667872 |

Cold maximum RSS for embedded sample runs under native macOS sandbox was 35487744 bytes for gotreesitter Language() and 7897088 for gositter. Sandbox profile denied network, process fork, and reads from the fixture directory and Go module cache. A control cat of the fixture in that profile failed. Both binaries completed. Only the macOS arm64 binaries were executed.

## Reproduction from probe directory

Run the pinned comparison and limits and the benchmark.

    rtk proxy env CGO_ENABLED=0 GOPROXY=off go test -run '^Test(ParserEvidence|GotBounds)$' -count=1 -v
    rtk proxy env CGO_ENABLED=0 GOMAXPROCS=2 go test -run '^$' -bench '^Benchmark(Got|Gos)/(Example.java|Example.cs|Script.csx)$' -benchmem -benchtime=250ms -count=3

For the Language() comparison use got-language-api-original.txt in place of got.go in a temporary copy. Commands for each candidate and cross target, using POSIX shell supported by zsh.

    for target_os in darwin linux; do
      for target_arch in arm64 amd64; do
        rtk proxy env CGO_ENABLED=0 GOPROXY=off GOOS="$target_os" GOARCH="$target_arch" go build -trimpath -ldflags='-s -w' -o "got-$target_os-$target_arch" native_main_got.go fixture.go got.go || exit 1
        rtk proxy env CGO_ENABLED=0 GOPROXY=off GOOS="$target_os" GOARCH="$target_arch" go build -trimpath -ldflags='-s -w' -o "gos-$target_os-$target_arch" native_main_gos.go fixture.go gos.go || exit 1
      done
    done

Build the baseline with native_main_baseline.go and fixture.go, or the aggregate with native_main_registry.go and fixture.go. For the original AI analyzer, extract the repository baseline with git archive into original/, copy lexical_probe_test.go.txt to original/internal/review/iteration_zero_lexical_probe_test.go and in original/ run:

    rtk proxy env CGO_ENABLED=0 go test -run '^TestIterationZeroLexicalProbe$' -bench '^BenchmarkIterationZeroLexicalProbe$' -benchmem -benchtime=250ms -count=1 -v ./internal/review

Invoke the Roslyn parser oracle in oracle/. It references compiler assemblies already present in the pinned installed SDK 10.0.401 and restores without package sources. The javac/javap oracle compiles only these synthetic inputs.

    rtk proxy mkdir -p oracle/empty-nuget java-out
    (cd oracle && rtk proxy env DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1 dotnet run --project Oracle.csproj)
    rtk proxy /Library/Java/JavaVirtualMachines/jdk-21.jdk/Contents/Home/bin/javac -proc:none -d java-out fixtures/Example.java fixtures/Unicode.java fixtures/Escaped.java
    rtk proxy /Library/Java/JavaVirtualMachines/jdk-21.jdk/Contents/Home/bin/javap -c -classpath java-out Unicode Escaped

Keep these sources only: report, go.mod, go.sum, fixtures/, fixture.go, got.go, got-language-api-original.txt, gos.go, probe_test.go, evidence_test.go, native_main_*.go, lexical_probe_test.go.txt, oracle/{global.json,Oracle.csproj,Program.cs}. The generated *_main.go files make main_*.txt redundant. Exclude the temporary checkout, binaries, native logs, and generated oracle output.
