export function score(value: number, enabled: boolean): number {
    // An if in a comment is not a branch.
    const label = "if";
    const adjust = (n: number): number => n + label.length;
    if (enabled) {
        return adjust(value);
    }
    return value;
}

export function moved(): number { return 42; }

export function baseline(): number { return 1; }
