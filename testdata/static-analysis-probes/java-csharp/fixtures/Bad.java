class Bad {
    int broken() { int x = ; return 0; }
    int recovered(int n) {
        if (n > 0) return n;
        return 0;
    }
}
