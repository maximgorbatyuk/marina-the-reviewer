function broken(): void {
    const value = ;
}

export function recovered(value: number): number {
    if (value > 0) {
        return value;
    }
    return 0;
}
