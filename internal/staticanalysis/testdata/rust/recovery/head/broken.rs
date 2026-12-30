fn broken() {
    let value = ;
}

fn recovered(value: i32) -> i32 {
    if value > 0 {
        return value;
    }
    0
}
