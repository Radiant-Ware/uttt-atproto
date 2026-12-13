//! RULESET-1 for ultimate tic-tac-toe: a pure function of its inputs, with no I/O, no
//! globals and no clock.
//!
//! A sub-board is closed once it is won or full; being sent to a closed sub-board grants a
//! free move in any open sub-board; playing inside a closed sub-board is illegal. See
//! `docs/DECISIONS.md`, RULESET-1.
//!
//! This is a port of the Go engine in `internal/rules`, and `fingerprint` emits the same
//! bytes for the same position, so the two implementations can be checked against each
//! other (and against the recorded 57-move game) instead of trusted.

use sha2::{Digest, Sha256};

/// A cell's content, and a won sub-board's owner.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Mark {
    Empty,
    X,
    O,
}

/// The plan names the cell type separately; the value set is the same.
pub type Cell = Mark;

impl Mark {
    pub fn other(self) -> Mark {
        match self {
            Mark::X => Mark::O,
            Mark::O => Mark::X,
            Mark::Empty => Mark::Empty,
        }
    }

    pub fn as_char(self) -> char {
        match self {
            Mark::X => 'X',
            Mark::O => 'O',
            Mark::Empty => '.',
        }
    }
}

/// One cell address: sub-board and cell, both 0..8 row-major.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct Pos {
    pub board: usize,
    pub cell: usize,
}

impl Pos {
    pub fn new(board: usize, cell: usize) -> Pos {
        Pos { board, cell }
    }
}

/// Which sub-board the player to move may play in.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Next {
    Any,
    Forced(usize),
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Outcome {
    Ongoing,
    XWins,
    OWins,
    Draw,
}

impl Outcome {
    fn as_char(self) -> char {
        match self {
            Outcome::XWins => 'X',
            Outcome::OWins => 'O',
            Outcome::Draw => 'D',
            Outcome::Ongoing => '.',
        }
    }
}

/// One position. Copied, never mutated: every function returns a new state.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct State {
    pub sub: [[Mark; 9]; 9],
    pub won: [Mark; 9],
    pub turn: Mark,
    pub next: Next,
    pub result: Outcome,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Error {
    GameOver,
    WrongBoard,
    CellOccupied,
    NotYourTurn,
    OutOfRange,
}

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let s = match self {
            Error::GameOver => "game is already over",
            Error::WrongBoard => "sub-board is not open to the player to move",
            Error::CellOccupied => "cell is already occupied",
            Error::NotYourTurn => "mover is not the player to move",
            Error::OutOfRange => "board or cell is outside 0..8",
        };
        write!(f, "rules: {s}")
    }
}

impl std::error::Error for Error {}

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

/// The starting position: empty boards, X to move, free choice of sub-board.
pub fn new() -> State {
    State {
        sub: [[Mark::Empty; 9]; 9],
        won: [Mark::Empty; 9],
        turn: Mark::X,
        next: Next::Any,
        result: Outcome::Ongoing,
    }
}

impl State {
    /// Whether the game has been decided. Derived from `result`; there is no second flag
    /// that could disagree with it.
    pub fn over(&self) -> bool {
        self.result != Outcome::Ongoing
    }

    pub fn is_open(&self, board: usize) -> bool {
        self.won[board] == Mark::Empty && self.sub[board].contains(&Mark::Empty)
    }

    fn any_open_board(&self) -> bool {
        (0..9).any(|b| self.is_open(b))
    }

    /// Whether the player to move may play in `board`. A constraint naming a closed
    /// sub-board is a free move; `play` normalises that, but a state built by hand may not.
    fn allows(&self, board: usize) -> bool {
        if !self.is_open(board) {
            return false;
        }
        match self.next {
            Next::Forced(f) if self.is_open(f) => board == f,
            _ => true,
        }
    }
}

/// Validate and apply a move. On error the input state is returned in `Err`'s place, so a
/// caller keeps its own copy untouched.
pub fn play(s: State, p: Pos) -> Result<State, Error> {
    if s.over() {
        return Err(Error::GameOver);
    }
    if p.board > 8 || p.cell > 8 {
        return Err(Error::OutOfRange);
    }
    if !s.allows(p.board) {
        return Err(Error::WrongBoard);
    }
    if s.sub[p.board][p.cell] != Mark::Empty {
        return Err(Error::CellOccupied);
    }

    let mut next = s;
    next.sub[p.board][p.cell] = s.turn;

    // A sub-board can only be won by the player who just placed in it, and a closed
    // sub-board is unreachable, so checking this one board is enough.
    if next.won[p.board] == Mark::Empty && has_line(next.sub[p.board], s.turn) {
        next.won[p.board] = s.turn;
    }

    if has_line(next.won, s.turn) {
        next.result = match s.turn {
            Mark::X => Outcome::XWins,
            _ => Outcome::OWins,
        };
    } else if !next.any_open_board() {
        next.result = Outcome::Draw;
    }

    next.turn = s.turn.other();

    // The cell you play becomes the sub-board your opponent must play in; if that sub-board
    // is closed, they get a free move. Normalising here keeps one representation per
    // position, which is what the fingerprint hashes.
    next.next = if next.is_open(p.cell) {
        Next::Forced(p.cell)
    } else {
        Next::Any
    };

    Ok(next)
}

/// `play` for a known player, for callers that map a repository author to a mark. `play`
/// alone cannot see who is writing, only whose turn it is.
pub fn play_as(s: State, who: Mark, p: Pos) -> Result<State, Error> {
    if !s.over() && who != s.turn {
        return Err(Error::NotYourTurn);
    }
    play(s, p)
}

/// Every move the player to move may make.
pub fn legal(s: State) -> Vec<Pos> {
    if s.over() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(9);
    for b in 0..9 {
        if !s.allows(b) {
            continue;
        }
        for (c, m) in s.sub[b].iter().enumerate() {
            if *m == Mark::Empty {
                out.push(Pos::new(b, c));
            }
        }
    }
    out
}

/// Fold `play` over a move list.
pub fn replay(moves: &[Pos]) -> Result<State, Error> {
    let mut s = new();
    for m in moves {
        s = play(s, *m)?;
    }
    Ok(s)
}

/// A stable hash of the whole position: every cell, every won sub-board, the turn, the
/// constraint and the result. Equal fingerprints mean equal positions.
///
/// The byte layout is fixed and matches the Go engine's, so a position can be compared
/// across the two implementations.
pub fn fingerprint(s: &State) -> String {
    let mut buf = Vec::with_capacity(128);
    buf.extend_from_slice(b"uttt.rules/v1");
    for board in &s.sub {
        buf.push(b'|');
        for m in board {
            buf.push(m.as_char() as u8);
        }
    }
    buf.push(b'|');
    for w in s.won {
        buf.push(w.as_char() as u8);
    }
    buf.push(b'|');
    buf.push(s.turn.as_char() as u8);
    buf.push(b'|');
    match s.next {
        Next::Forced(b) => {
            buf.push(b'F');
            buf.extend_from_slice(b.to_string().as_bytes());
        }
        Next::Any => buf.push(b'A'),
    }
    buf.push(b'|');
    buf.push(s.result.as_char() as u8);

    let mut hasher = Sha256::new();
    hasher.update(&buf);
    let digest = hasher.finalize();
    let mut out = String::with_capacity(64);
    for byte in digest {
        out.push_str(&format!("{byte:02x}"));
    }
    out
}

fn has_line(g: [Mark; 9], who: Mark) -> bool {
    if who == Mark::Empty {
        return false;
    }
    LINES
        .iter()
        .any(|l| g[l[0]] == who && g[l[1]] == who && g[l[2]] == who)
}
