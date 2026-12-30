class Sample
{
    static int Score(int value, bool enabled)
    {
        // An if in a comment is not a branch.
        string label = "if";
        System.Func<int, int> adjust = n => n + label.Length;
        if (enabled)
        {
            return adjust(value);
        }
        return value;
    }

    static int Moved() { return 42; }

    static int Baseline() { return 1; }
}
