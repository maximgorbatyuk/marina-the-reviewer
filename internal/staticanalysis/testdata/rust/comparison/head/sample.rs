fn score(value: i32, enabled: bool) -> i32 {
    // An if in a comment is not a branch.
    let label = "if";
    let adjust = |n: i32| n + label.len() as i32;
    if enabled {
        return adjust(value);
    }
    value
}

fn moved() -> i32 { 42 }

fn baseline() -> i32 { 1 }
