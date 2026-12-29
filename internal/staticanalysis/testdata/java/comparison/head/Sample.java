class Sample {
    static int score(int value, boolean enabled) {
        // An if in a comment is not a branch.
        String label = "if";
        java.util.function.IntUnaryOperator adjust = n -> n + label.length();
        if (enabled) {
            return adjust.applyAsInt(value);
        }
        return value;
    }

    static int moved() { return 42; }

    static int baseline() { return 1; }
}
