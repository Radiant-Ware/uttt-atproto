//! What RULESET-1 costs, measured on the operations the server actually performs.
//!
//!     cargo bench                      # table, one line per case
//!     cargo bench -- --json            # the same numbers as one JSON object, for a diff
//!
//! No criterion: it would be ~30 crates in the lock file of a crate whose only dependency is
//! `sha2`, and what this needs is narrower than what it offers. What a useful number needs is
//! here: a warm-up run, iteration counts calibrated per case, several samples, `black_box` so
//! the optimiser cannot delete the work, and enough information (spread, units per second) to
//! tell a real change from noise. Run two commits and diff the JSON if you want regression
//! detection; criterion is the upgrade if you want confidence intervals.
//!
//! The cases are chosen from the call path rather than from the API surface: `fingerprint` is
//! computed on every move by the actor (it is the transcript in the state event), `replay` is
//! what the conformance suite and any reindex perform, and `legal` is the hot path a search or
//! an opponent model would hammer.

use std::hint::black_box;
use std::time::{Duration, Instant};

use uttt_rules::{Pos, State, fingerprint, legal, new, play, replay};

/// How long one sample should take. Long enough to swamp timer noise, short enough that the
/// whole run stays under a couple of seconds.
const SAMPLE_BUDGET: Duration = Duration::from_millis(50);
/// Samples per case. The fastest one is reported, which is the standard low-noise estimator:
/// the minimum is "this is what the code does when the machine is not getting in the way".
const SAMPLES: usize = 9;

/// xorshift64*, so the workload is identical on every machine and every run.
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

fn random_game(rng: &mut Rng) -> Vec<Pos> {
    let mut s: State = new();
    let mut moves = Vec::new();
    while !s.over() {
        let opts = legal(s);
        if opts.is_empty() {
            break;
        }
        let p = opts[rng.below(opts.len())];
        s = play(s, p).expect("a legal move was rejected");
        moves.push(p);
    }
    moves
}

struct Measurement {
    name: &'static str,
    iters: u64,
    units: u64,
    min_ns: f64,
    mean_ns: f64,
    spread_pct: f64,
}

impl Measurement {
    fn per_second(&self) -> f64 {
        1e9 / self.min_ns
    }
}

/// Time `f` well enough to compare two commits on one machine. `f` returns how many units of
/// work one iteration did, so a case that replays a whole game can report per move.
fn measure<F: FnMut() -> u64>(name: &'static str, mut f: F) -> Measurement {
    // Warm up: caches, branch predictors, and the allocator's free lists all start cold.
    let units_per_iter = black_box(f()).max(1);

    // Calibrate: double the iterations until one sample spends the budget.
    let mut iters: u64 = 1;
    loop {
        let start = Instant::now();
        for _ in 0..iters {
            black_box(f());
        }
        if start.elapsed() >= SAMPLE_BUDGET || iters >= 1 << 20 {
            break;
        }
        iters *= 2;
    }

    let mut samples = Vec::with_capacity(SAMPLES);
    for _ in 0..SAMPLES {
        let start = Instant::now();
        for _ in 0..iters {
            black_box(f());
        }
        samples.push(start.elapsed().as_nanos() as f64 / (iters * units_per_iter) as f64);
    }
    samples.sort_by(|a, b| a.partial_cmp(b).expect("no NaN timings"));

    let min_ns = samples[0];
    let mean_ns = samples.iter().sum::<f64>() / samples.len() as f64;
    let worst = samples[samples.len() - 1];
    Measurement {
        name,
        iters,
        units: units_per_iter,
        min_ns,
        mean_ns,
        spread_pct: (worst - min_ns) / min_ns * 100.0,
    }
}

fn main() {
    let json = std::env::args().any(|a| a == "--json");

    // A pool of finished games, both as moves and as positions, so replay and fingerprint have
    // a realistic distribution rather than one hand-picked game.
    let mut rng = Rng(0x9e37_79b9_7f4a_7c15);
    let games: Vec<Vec<Pos>> = (0..2000).map(|_| random_game(&mut rng)).collect();
    let total_moves: usize = games.iter().map(|g| g.len()).sum();
    let mean_game = total_moves as f64 / games.len() as f64;

    // Positions at a spread of depths, plus the finished positions themselves.
    let mut positions: Vec<State> = games
        .iter()
        .map(|g| replay(g).expect("recorded game"))
        .collect();
    positions.extend((0..2000).map(|_| {
        let g = &games[rng.below(games.len())];
        let cut = rng.below(g.len().max(1));
        replay(&g[..cut]).expect("prefix replays")
    }));

    // Finished games are in `positions` on purpose — fingerprint and legal are worth measuring
    // on them — but `play` needs somewhere to move, so it takes from the live ones only.
    let live: Vec<State> = positions.iter().copied().filter(|s| !s.over()).collect();

    let mut results = Vec::new();
    let mut cursor = 0usize;
    let mut next_position = || {
        cursor = (cursor + 1) % positions.len();
        positions[cursor]
    };

    // Per move: the actor computes this for every state event.
    results.push(measure("fingerprint", || {
        black_box(fingerprint(&next_position()));
        1
    }));

    // Per call: legal-move generation on a real position.
    results.push(measure("legal", || {
        black_box(legal(next_position()));
        1
    }));

    // Per call: a move, including the state transition and the win detection it does.
    let mut live_cursor = 0usize;
    results.push(measure("play", || {
        live_cursor = (live_cursor + 1) % live.len();
        let s = live[live_cursor];
        let opts = legal(s);
        let p = *opts.first().expect("a live position has a legal move");
        black_box(play(s, p).expect("legal move"));
        1
    }));

    // Per move: a whole game replayed, which is what the conformance suite and a reindex do.
    let mut game_cursor = 0usize;
    results.push(measure("replay (per move)", || {
        game_cursor = (game_cursor + 1) % games.len();
        let g = &games[game_cursor];
        black_box(replay(g).expect("recorded game"));
        g.len() as u64
    }));

    // Per call: a fresh board, the allocation every match starts with.
    results.push(measure("new", || {
        black_box(new());
        1
    }));

    if json {
        let cases: Vec<serde_json::Value> = results
            .iter()
            .map(|m| {
                serde_json::json!({
                    "case": m.name,
                    "min_ns_per_unit": m.min_ns,
                    "mean_ns_per_unit": m.mean_ns,
                    "spread_pct": m.spread_pct,
                    "iters": m.iters,
                    "units_per_iter": m.units,
                    "units_per_second": m.per_second(),
                })
            })
            .collect();
        println!(
            "{}",
            serde_json::json!({
                "library": "uttt-rules",
                "games": games.len(),
                "moves": total_moves,
                "mean_game_moves": mean_game,
                "state_bytes": std::mem::size_of::<State>(),
                "cases": cases,
            })
        );
        return;
    }

    println!(
        "uttt-rules bench: {} games, {total_moves} moves, {mean_game:.1} moves a game, \
         State is {} bytes",
        games.len(),
        std::mem::size_of::<State>()
    );
    println!();
    println!(
        "{:<18} {:>12} {:>12} {:>9} {:>14}",
        "case", "best ns/unit", "mean ns/unit", "spread", "units/s"
    );
    for m in &results {
        println!(
            "{:<18} {:>12.2} {:>12.2} {:>8.1}% {:>14.0}",
            m.name,
            m.min_ns,
            m.mean_ns,
            m.spread_pct,
            m.per_second()
        );
    }
    println!();
    println!("best of {SAMPLES} samples, iterations calibrated per case.");
}
