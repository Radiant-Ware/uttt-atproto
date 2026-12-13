//! Cross-language conformance: the same move list must produce the same fingerprint in the
//! Go engine, the Rust engine and whatever replaces them. The fixture is a real game that
//! was played through two atproto repositories on 2026-12-10.

use serde_json::Value;
use uttt_rules::*;

fn fixture() -> Value {
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../testdata/spike-game.json"
    );
    let raw = std::fs::read_to_string(path).expect("fixture");
    serde_json::from_str(&raw).expect("fixture json")
}

fn moves_of(v: &Value) -> Vec<Pos> {
    v["moves"]
        .as_array()
        .expect("moves")
        .iter()
        .map(|m| {
            Pos::new(
                m["value"]["board"].as_u64().expect("board") as usize,
                m["value"]["cell"].as_u64().expect("cell") as usize,
            )
        })
        .collect()
}

#[test]
fn the_recorded_game_replays_to_the_go_fingerprint() {
    let v = fixture();
    let moves = moves_of(&v);
    assert_eq!(moves.len(), 57, "the fixture is a 57-move game");

    let s = replay(&moves).expect("replay");
    assert_eq!(s.result, Outcome::Draw);
    assert!(s.over());

    // The Go engine computed this while the moves were being written; the Rust engine must
    // agree, byte for byte, or one of them is wrong.
    assert_eq!(
        fingerprint(&s),
        "2cad93b729928516a9b07b2274630fa09dcdfbe1661e99b02613313195c2ee67"
    );
}

#[test]
fn a_truncated_chain_is_a_different_position() {
    let v = fixture();
    let moves = moves_of(&v);
    let full = fingerprint(&replay(&moves).unwrap());
    let half = fingerprint(&replay(&moves[..moves.len() / 2]).unwrap());
    assert_ne!(full, half);
    let prefix = replay(&moves[..1]).unwrap();
    assert_eq!(prefix.turn, Mark::O);
    assert_eq!(prefix.sub[moves[0].board][moves[0].cell], Mark::X);
}

#[test]
fn every_prefix_is_reachable_move_by_move() {
    let v = fixture();
    let moves = moves_of(&v);
    let mut s = new();
    for (i, m) in moves.iter().enumerate() {
        s = play(s, *m).unwrap_or_else(|e| panic!("move {i} {m:?}: {e}"));
        assert_eq!(s.turn, if i % 2 == 0 { Mark::O } else { Mark::X });
    }
    assert_eq!(fingerprint(&s), fingerprint(&replay(&moves).unwrap()));
}
