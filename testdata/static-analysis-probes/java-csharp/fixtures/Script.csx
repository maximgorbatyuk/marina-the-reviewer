#r "not-a-real-assembly.dll"
#load "not-a-real-script.csx"
using System;
Console.WriteLine(Compute(1));
int Compute(int n) {
    if (n > 0) return n;
    return 0;
}
