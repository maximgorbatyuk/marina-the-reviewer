using System;
partial class Example {
    private readonly int value;
    public Example(int value) => this.value = value;
    public Example(string value) : this(value.Length) {}
    public int Value { get => value; }

    public int Route(object item) {
        // if (item is null) return -1;
        string text = $$"""if {value} {{value}}""";
        int Local(int n) {
            if (n > 0) return n;
            return value;
        }
        try {
            int number = item is int value ? value : 0;
            return number is > 0 ? Local(number) : text.Length;
        } catch (ArgumentException) {
            return -1;
        }
    }
    public int Route() => value;
}
