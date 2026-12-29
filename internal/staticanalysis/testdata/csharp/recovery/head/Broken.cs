class Broken
{
    static void Fail()
    {
        int value = ;
    }

    static int Recovered(int value)
    {
        if (value > 0)
        {
            return value;
        }
        return 0;
    }
}
