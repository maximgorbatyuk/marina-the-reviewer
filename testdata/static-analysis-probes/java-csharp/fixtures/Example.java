package sample;
record Example(int value) {
    Example {
        if (value < 0) throw new IllegalArgumentException();
    }

    Example(String input) { this(input.length()); }

    int route(int n) {
        // if (n == 3) return 3;
        String text = """
            if (false) return -1;
            """;
        java.util.function.IntUnaryOperator nested = x -> {
            if (x > 1) return x;
            return text.length();
        };
        try {
            return switch (n) {
                case 0, 1 -> nested.applyAsInt(n);
                default -> value;
            };
        } catch (RuntimeException ex) {
            return -1;
        }
    }

    int route() { return 0; }

    static class Helper {
        boolean check() { return true; }
    }
}
