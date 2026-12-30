export function score(value, enabled) {
    // An if in a comment is not a branch.
    const label = "if";
    const adjust = n => n + label.length;
    if (enabled) {
        return adjust(value);
    }
    return value;
}

export function moved() { return 42; }

export function baseline() { return 1; }
