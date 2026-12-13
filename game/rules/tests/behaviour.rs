use uttt_rules::*;

fn at(board: usize, cell: usize) -> Pos {
    Pos::new(board, cell)
}

/// Build a position from a compact description, asserting the fixture's own invariants so
/// a bad fixture fails loudly instead of testing nonsense.
fn position(subs: &[(usize, &str)], won: &[(usize, Mark)], turn: Mark, next: Next) -> State {
    let mut s = new();
    s.turn = turn;
    s.next = next;
    for (b, spec) in subs {
        assert_eq!(spec.len(), 9, "bad fixture {spec}");
        for (i, ch) in spec.chars().enumerate() {
            s.sub[*b][i] = match ch {
                'X' => Mark::X,
                'O' => Mark::O,
                _ => Mark::Empty,
            };
        }
    }
    for (b, m) in won {
        s.won[*b] = *m;
    }
    s
}

fn has_line(g: [Mark; 9], who: Mark) -> bool {
    const L: [[usize; 3]; 8] = [
        [0, 1, 2],
        [3, 4, 5],
        [6, 7, 8],
        [0, 3, 6],
        [1, 4, 7],
        [2, 5, 8],
        [0, 4, 8],
        [2, 4, 6],
    ];
    L.iter()
        .any(|l| g[l[0]] == who && g[l[1]] == who && g[l[2]] == who)
}

#[test]
fn first_move_any_board_any_cell() {
    for p in [at(0, 0), at(4, 4), at(8, 8)] {
        let s = play(new(), p).expect("first move");
        assert_eq!(s.sub[p.board][p.cell], Mark::X, "cell {p:?}");
        assert_eq!(s.turn, Mark::O);
        assert_eq!(s.result, Outcome::Ongoing);
        assert_eq!(s.next, Next::Forced(p.cell));
    }
}

#[test]
fn forced_move() {
    // X plays the centre cell of the centre board, so O must play board 4.
    let s = play(new(), at(4, 4)).unwrap();
    assert_eq!(legal(s).len(), 8, "board 4 has eight empty cells left");
    for b in 0..9 {
        let r = play(s, at(b, 0));
        if b == 4 {
            assert!(r.is_ok());
        } else {
            assert_eq!(r, Err(Error::WrongBoard), "board {b}");
        }
    }
}

#[test]
fn free_move_after_full_board() {
    // XOX / XOO / OXX: full, no line.
    let s = position(&[(1, "XOXXOOOXX")], &[], Mark::X, Next::Forced(1));
    assert!(!has_line(s.sub[1], Mark::X) && !has_line(s.sub[1], Mark::O));
    assert!(!s.is_open(1), "board 1 should be full");

    let next = play(s, at(0, 0)).expect("free move");
    assert_eq!(next.turn, Mark::O);
    assert_eq!(next.next, Next::Forced(0));
    assert_eq!(play(s, at(1, 3)), Err(Error::WrongBoard));
    let moves = legal(s);
    assert_eq!(moves.len(), 72);
    assert!(moves.iter().all(|p| p.board != 1));
}

#[test]
fn free_move_after_won_board() {
    let s = position(
        &[(2, "XXX......")],
        &[(2, Mark::X)],
        Mark::O,
        Next::Forced(2),
    );
    let next = play(s, at(7, 0)).expect("free move");
    assert_eq!(next.won[2], Mark::X);
    assert_eq!(
        next.sub[2][3],
        Mark::Empty,
        "nothing written into the won board"
    );
    assert_eq!(play(s, at(2, 3)), Err(Error::WrongBoard));
    assert!(legal(s).iter().all(|p| p.board != 2));
}

#[test]
fn free_move_is_confined_to_the_only_open_board() {
    let s = position(
        &[(5, "XOXXOOOXX"), (6, "XOXXOOOXX"), (7, ".........")],
        &[
            (0, Mark::X),
            (1, Mark::X),
            (2, Mark::O),
            (3, Mark::O),
            (4, Mark::O),
            (8, Mark::X),
        ],
        Mark::X,
        Next::Forced(0), // names a closed board, so a free move
    );
    let moves = legal(s);
    assert_eq!(moves.len(), 9, "only board 7 is open");
    assert!(moves.iter().all(|p| p.board == 7));
    assert_eq!(play(s, at(0, 0)), Err(Error::WrongBoard));
}

#[test]
fn playing_inside_a_won_board_is_rejected() {
    let s = position(&[(3, "OOO......")], &[(3, Mark::O)], Mark::X, Next::Any);
    assert_eq!(play(s, at(3, 4)), Err(Error::WrongBoard));
    assert_eq!(
        play(s, at(3, 0)),
        Err(Error::WrongBoard),
        "board check precedes cell check"
    );
    assert!(legal(s).iter().all(|p| p.board != 3));
    assert_eq!(legal(s).len(), 72);
}

#[test]
fn not_your_turn() {
    assert_eq!(play_as(new(), Mark::O, at(0, 0)), Err(Error::NotYourTurn));
    assert!(play_as(new(), Mark::X, at(0, 0)).is_ok());
    let after_x = play(new(), at(4, 4)).unwrap();
    assert_eq!(play_as(after_x, Mark::X, at(4, 0)), Err(Error::NotYourTurn));
    assert!(play_as(after_x, Mark::O, at(4, 0)).is_ok());
}

#[test]
fn occupied_cell() {
    let forced = position(&[(0, "X........")], &[], Mark::O, Next::Forced(0));
    assert_eq!(play(forced, at(0, 0)), Err(Error::CellOccupied));
    let free = position(&[(0, "X........")], &[], Mark::O, Next::Any);
    assert_eq!(play(free, at(0, 0)), Err(Error::CellOccupied));
}

#[test]
fn sub_board_win_in_every_line() {
    const LINES: [[usize; 3]; 8] = [
        [0, 1, 2],
        [3, 4, 5],
        [6, 7, 8],
        [0, 3, 6],
        [1, 4, 7],
        [2, 5, 8],
        [0, 4, 8],
        [2, 4, 6],
    ];
    for line in LINES {
        let mut spec = ['.'; 9];
        spec[line[0]] = 'X';
        spec[line[1]] = 'X';
        let spec: String = spec.iter().collect();
        let s = position(&[(0, &spec)], &[], Mark::X, Next::Forced(0));
        let next = play(s, at(0, line[2])).expect("completing the line");
        assert_eq!(next.won[0], Mark::X, "line {:?}", line);
        assert_eq!(next.result, Outcome::Ongoing, "one board is not a win");
    }
}

#[test]
fn macro_win_in_every_line() {
    const LINES: [[usize; 3]; 8] = [
        [0, 1, 2],
        [3, 4, 5],
        [6, 7, 8],
        [0, 3, 6],
        [1, 4, 7],
        [2, 5, 8],
        [0, 4, 8],
        [2, 4, 6],
    ];
    for line in LINES {
        let s = position(
            &[(line[2], "XX.......")],
            &[(line[0], Mark::X), (line[1], Mark::X)],
            Mark::X,
            Next::Forced(line[2]),
        );
        assert!(!has_line(s.won, Mark::X), "fixture already won");
        let next = play(s, at(line[2], 2)).expect("macro win");
        assert_eq!(next.won[line[2]], Mark::X);
        assert_eq!(next.result, Outcome::XWins);
    }
    let s = position(
        &[(6, "OO.......")],
        &[(0, Mark::O), (3, Mark::O)],
        Mark::O,
        Next::Forced(6),
    );
    assert_eq!(play(s, at(6, 2)).unwrap().result, Outcome::OWins);
}

#[test]
fn draw_when_every_board_closes() {
    let full = "XOXXOOOXX";
    let s = position(
        &[(5, full), (6, "XOXXXOOO."), (7, full)],
        &[
            (0, Mark::X),
            (1, Mark::X),
            (2, Mark::O),
            (3, Mark::O),
            (4, Mark::O),
            (8, Mark::X),
        ],
        Mark::X,
        Next::Forced(6),
    );
    assert_eq!(legal(s).len(), 1);
    let next = play(s, at(6, 8)).expect("last cell");
    assert_eq!(next.result, Outcome::Draw);
    assert!(next.over());
    assert!(legal(next).is_empty());
    assert_eq!(play(next, at(7, 0)), Err(Error::GameOver));
}

#[test]
fn move_after_the_game_is_over() {
    let mut s = new();
    s.result = Outcome::XWins;
    assert_eq!(play(s, at(5, 0)), Err(Error::GameOver));
    assert_eq!(play_as(s, s.turn, at(5, 0)), Err(Error::GameOver));
    assert!(legal(s).is_empty());
}

#[test]
fn legal_on_a_new_state() {
    let moves = legal(new());
    assert_eq!(moves.len(), 81);
    assert_eq!(moves[0], at(0, 0));
    assert_eq!(moves[80], at(8, 8));
}

#[test]
fn out_of_range() {
    for p in [at(9, 0), at(0, 9), at(9, 9)] {
        assert_eq!(play(new(), p), Err(Error::OutOfRange), "{p:?}");
    }
    let mut over = new();
    over.result = Outcome::XWins;
    assert_eq!(
        play(over, at(9, 9)),
        Err(Error::GameOver),
        "over wins over range"
    );
}

#[test]
fn fingerprint_distinguishes_positions() {
    let base = new();
    assert_eq!(fingerprint(&base).len(), 64);
    assert_eq!(fingerprint(&base), fingerprint(&new()));

    let mut turn = new();
    turn.turn = Mark::O;
    let mut next = new();
    next.next = Next::Forced(0);
    let mut cell = new();
    cell.sub[0][0] = Mark::X;
    let mut won = new();
    won.won[0] = Mark::X;
    let mut result = new();
    result.result = Outcome::Draw;

    let mut seen = std::collections::HashSet::new();
    seen.insert(fingerprint(&base));
    for (name, s) in [
        ("turn", turn),
        ("next", next),
        ("cell", cell),
        ("won", won),
        ("result", result),
    ] {
        assert!(
            seen.insert(fingerprint(&s)),
            "{name} hashes like an earlier position"
        );
    }
}

#[test]
fn legal_is_total() {
    // A deterministic walk over random games: legal must equal the playable cells, and
    // every one of them must play.
    let mut seed: u64 = 42;
    let mut next_rand = move || {
        seed = seed
            .wrapping_mul(6364136223846793005)
            .wrapping_add(1442695040888963407);
        (seed >> 33) as usize
    };
    for _game in 0..20 {
        let mut s = new();
        while !s.over() {
            let moves = legal(s);
            let forced = match s.next {
                Next::Forced(f) if s.is_open(f) => Some(f),
                _ => None,
            };
            let playable: usize = (0..9)
                .filter(|b| s.is_open(*b) && (forced.is_none() || forced == Some(*b)))
                .map(|b| s.sub[b].iter().filter(|m| **m == Mark::Empty).count())
                .sum();
            assert_eq!(moves.len(), playable);
            for p in &moves {
                assert_eq!(s.sub[p.board][p.cell], Mark::Empty);
                assert!(play(s, *p).is_ok(), "legal offered an illegal move {p:?}");
            }
            let pick = moves[next_rand() % moves.len()];
            s = play(s, pick).unwrap();
        }
    }
}

#[test]
fn replay_rejects_the_illegal_move_it_reaches() {
    // X plays the centre, so O's first move must be in board 4.
    assert_eq!(replay(&[at(4, 4), at(0, 0)]), Err(Error::WrongBoard));
    assert!(replay(&[at(4, 4), at(4, 0)]).is_ok());
}

#[test]
fn replay_is_deterministic() {
    let moves: Vec<Pos> = (0..12)
        .map(|i| at((i * 7) % 9, (i * 5) % 9))
        .filter(|p| play(new(), *p).is_ok())
        .collect();
    let _ = &moves;
    // A short legal game, replayed twice, hashes the same. (A random 81-move walk lives in
    // legal_is_total; this one is fixed so a failure names a specific move list.)
    let game = [at(4, 4), at(4, 0), at(0, 1), at(1, 0), at(0, 0)];
    let a = replay(&game).unwrap();
    let b = replay(&game).unwrap();
    assert_eq!(fingerprint(&a), fingerprint(&b));
    assert_eq!(a, b);
}

#[test]
fn play_does_not_change_the_input() {
    let before = new();
    let _ = play(before, at(4, 4)).unwrap();
    assert_eq!(fingerprint(&before), fingerprint(&new()));
    assert_eq!(before.turn, Mark::X);
    assert_eq!(before.sub[4][4], Mark::Empty);
}
