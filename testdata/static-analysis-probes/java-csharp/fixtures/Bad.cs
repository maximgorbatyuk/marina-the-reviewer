class Bad {
    int Broken() { int x = ; return 0; }
    int Recovered(int n) {
        if (n > 0) return n;
        return 0;
    }
}
