package staticanalysis

import (
	"path/filepath"
	"testing"
)

func TestStaticCSharpTypeParts(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const first = `using Component = Fixtures.Support.Component;
using Whole = System.Int32;
namespace Fixtures.App;
abstract partial class Service<T> {
    Component first;
    Service(Component first) { this.first = first; }
    partial void Observe(Whole value);
}
`
	const before = `namespace Fixtures.App;
abstract partial class Service<T> {
    partial void Observe(int value) {}
    bool Check(bool a) => a;
}
`
	const after = `using Toggle = System.Boolean;
using Fixtures.Support;
namespace Fixtures.App;
abstract partial class Service<T> {
    Task task, second;
    partial void Observe(int value) {}
    bool Check(bool a, Toggle b, bool? nullable, params bool[] flags) => a && b;
    abstract int Route(int value);
    abstract int Route(Task value);
    class Detail { int item; int Check(int value) => item + value; }
}
`
	left, right := filepath.Join(repo, "Reader.cs"), filepath.Join(repo, "Reader.More.cs")
	writeFixtureSource(t, left, first)
	writeFixtureSource(t, right, before)
	writeFixtureSource(t, filepath.Join(repo, "Component.cs"), "namespace Fixtures.Support; class Component {}\n")
	writeFixtureSource(t, filepath.Join(repo, "Task.cs"), "namespace Fixtures.Support; class Task {}\n")
	writeFixtureSource(t, filepath.Join(repo, "Foreign.cs"), "namespace Fixtures.Other; class Service<T> { int first, second; }\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, right, after)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, CSharp, map[RuleID]int{
		MaxMethodsPerType: 2, MaxFieldsPerType: 1, MaxDependenciesPerType: 1,
		MaxReferencedTypes: 1, MaxBooleanParameters: 1,
	})
	assertPinnedTypeAdapter(t, result, map[RuleID][2]int{
		MaxMethodsPerType: {2, 4}, MaxFieldsPerType: {1, 3}, MaxDependenciesPerType: {1, 2},
		MaxReferencedTypes: {1, 2}, MaxBooleanParameters: {1, 2},
	}, "Reader.More.cs")
}

func TestStaticCSharpPartialMethodCanonicalDefinition(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "Definitions.cs"), `namespace Demo;
partial class Processor { partial void Track(Data value); }
class Data {}
`)
	file := filepath.Join(repo, "Implementation.cs")
	writeFixtureSource(t, file, "namespace Demo; partial class Processor {}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `namespace Demo;
partial class Processor {
    partial void Track(Demo.Data value) {}
    void Track(int value) {}
}
`)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, CSharp, map[RuleID]int{MaxMethodsPerType: 1})
	assertPinnedTypeAdapter(t, result, map[RuleID][2]int{MaxMethodsPerType: {1, 2}}, "Implementation.cs")
}

func TestStaticCSharpGlobalBooleanAliases(t *testing.T) {
	for _, second := range []string{"Ready", "Runtime.Boolean", "Runtime::Boolean"} {
		t.Run(second, func(t *testing.T) { checkCSharpGlobalBooleanAliases(t, second) })
	}
}

func checkCSharpGlobalBooleanAliases(t *testing.T, second string) {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "Flags.cs"), "global using Switch = System.Boolean;\nglobal using Ready = bool;\nglobal using Runtime = System;\n")
	file := filepath.Join(repo, "Reviews.cs")
	writeFixtureSource(t, file, `namespace Demo {
    class Review {
        bool All(Switch first) => first;
    }
}
namespace Counters {
    using Switch = int;
    class Review { bool All(Switch first) => first != 0; }
}
`)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `namespace Demo {
    class Review {
        bool All(Switch first, `+second+` second) => first && second;
        bool Generic<Ready>(Ready first, Ready second) => true;
    }
}
namespace Counters {
    using Switch = int;
    class Review { bool All(Switch first, Switch second) => first + second != 0; }
}
`)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, CSharp, map[RuleID]int{MaxBooleanParameters: 1})
	assertPinnedTypeAdapter(t, result, map[RuleID][2]int{MaxBooleanParameters: {1, 2}}, "Reviews.cs")
	if result.Findings[0].DeclaringType != "Demo.Review" {
		t.Fatalf("unexpected global alias resolution: %+v", result.Findings[0])
	}
}
