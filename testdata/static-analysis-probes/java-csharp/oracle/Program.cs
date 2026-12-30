using System;
using System.IO;
using System.Linq;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;

foreach (var name in new[] {"Example.cs", "Bad.cs", "Script.csx", "TopLevel.cs"})
{
    var options = CSharpParseOptions.Default.WithKind(
        name.EndsWith(".csx") ? SourceCodeKind.Script : SourceCodeKind.Regular);
    var contents = File.ReadAllText(Path.Join("../fixtures", name));
    var tree = CSharpSyntaxTree.ParseText(contents, options);
    Console.WriteLine($"{name} errors={string.Join(", ", tree.GetDiagnostics().Select(d => d.Id))}");
    foreach (var node in tree.GetRoot().DescendantNodes(descendIntoTrivia: true))
    {
        switch (node)
        {
            case ConditionalExpressionSyntax conditional:
                Console.WriteLine($"  {conditional.Span} condition={conditional.Condition}");
                break;
            case ReferenceDirectiveTriviaSyntax or LoadDirectiveTriviaSyntax:
                Console.WriteLine($"  {node.Span} directive={node}");
                break;
        }
    }
}
