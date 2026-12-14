use std::time::Instant;
use uttt_rules::{State, legal, new, play, replay};

struct Rng(u64);
impl Rng {
    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        self.0 = x;
        x
    }
    fn below(&mut self, n: usize) -> usize {
        (self.next() % n as u64) as usize
    }
}

/// Play one pseudo-random game to completion, returning its move list.
fn random_game(rng: &mut Rng) -> Vec<(usize, usize)> {
    let mut s: State = new();
    let mut moves = Vec::new();
    while !s.over() {
        let opts = legal(s);
        if opts.is_empty() {
            break;
        }
        let p = opts[rng.below(opts.len())];
        s = play(s, p).expect("legal move rejected");
        moves.push((p.board, p.cell));
    }
    moves
}

fn main() {
    println!(
        "size_of::<State>() = {} bytes",
        std::mem::size_of::<State>()
    );

    let mut rng = Rng(0x9e3779b97f4a7c15);
    let games: Vec<Vec<(usize, usize)>> = (0..2000).map(|_| random_game(&mut rng)).collect();
    let total_moves: usize = games.iter().map(|g| g.len()).sum();
    println!(
        "games = {}, moves = {}, mean game = {:.1} moves",
        games.len(),
        total_moves,
        total_moves as f64 / games.len() as f64
    );

    // Replay throughput: the operation the indexer and the conformance suite perform.
    let iters = 200;
    let start = Instant::now();
    for _ in 0..iters {
        for g in &games {
            let mv: Vec<_> = g.iter().map(|&(b, c)| uttt_rules::Pos::new(b, c)).collect();
            replay(&mv).expect("recorded game must replay");
        }
    }
    let elapsed = start.elapsed();
    let replayed = iters * total_moves;
    println!(
        "replay: {} moves in {:.3?} => {:.1} ns/move, {:.2} M moves/s",
        replayed,
        elapsed,
        elapsed.as_nanos() as f64 / replayed as f64,
        replayed as f64 / elapsed.as_secs_f64() / 1e6
    );

    // Legal-move generation, the hot path a search or an opponent model would use.
    let iters = 20_000;
    let mut options = 0usize;
    let mut played = 0usize;
    let start = Instant::now();
    for _ in 0..iters {
        let mut s = new();
        let mut rng = Rng(0x1234_5678_9abc_def1);
        let mut guard = 0;
        while !s.over() && guard < 90 {
            let opts = legal(s);
            // `options` is what `legal` produced; `played` is what the board consumed. They
            // are different numbers, and at 81 cells a game the second one cannot be large.
            options += opts.len();
            let p = opts[rng.below(opts.len())];
            s = play(s, p).unwrap();
            guard += 1;
            played += 1;
        }
    }
    let elapsed = start.elapsed();
    println!(
        "generate+play: {:.3?} for {} games: {:.1} ns per legal option, {:.1} ns per move",
        elapsed,
        iters,
        elapsed.as_nanos() as f64 / options as f64,
        elapsed.as_nanos() as f64 / played as f64
    );
    println!("(options generated: {options}, moves played: {played})");
}
