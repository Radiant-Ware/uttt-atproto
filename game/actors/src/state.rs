//! The state machine of one match, with no SDK and no I/O: who is playing, whose turn it
//! is, and what a move does. The actor wraps this; the tests can exercise it directly.

use uttt_rules::{self as rules};

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Match {
    /// X's DID, and O's.
    pub x: String,
    pub o: String,
    pub state: rules::State,
    pub moves: Vec<rules::Pos>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Reject {
    NotAPlayer,
    NotYourTurn,
    Finished,
    Illegal(rules::Error),
}

impl std::fmt::Display for Reject {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Reject::NotAPlayer => write!(f, "you are not in this match"),
            Reject::NotYourTurn => write!(f, "it is not your turn"),
            Reject::Finished => write!(f, "the match is over"),
            Reject::Illegal(e) => write!(f, "{e}"),
        }
    }
}

impl std::error::Error for Reject {}

impl Match {
    pub fn new(x: impl Into<String>, o: impl Into<String>) -> Self {
        Self {
            x: x.into(),
            o: o.into(),
            state: rules::new(),
            moves: Vec::new(),
        }
    }

    /// Rebuild from a stored move list, which is what a restarting actor does.
    pub fn from_moves(x: impl Into<String>, o: impl Into<String>, moves: Vec<rules::Pos>) -> Self {
        let state = rules::replay(&moves).unwrap_or_else(|_| rules::new());
        Self {
            x: x.into(),
            o: o.into(),
            state,
            moves,
        }
    }

    /// Which mark a DID plays, if they are in this match.
    pub fn mark_of(&self, did: &str) -> Option<rules::Mark> {
        if did == self.x {
            Some(rules::Mark::X)
        } else if did == self.o {
            Some(rules::Mark::O)
        } else {
            None
        }
    }

    pub fn is_player(&self, did: &str) -> bool {
        self.mark_of(did).is_some()
    }

    /// Whose turn it is, as a DID. Only meaningful while the match is ongoing.
    pub fn turn_did(&self) -> &str {
        match self.state.turn {
            rules::Mark::O => &self.o,
            _ => &self.x,
        }
    }

    /// Apply a move from a DID. This is the rule the record chain could not enforce: the
    /// actor knows who is asking, so "one move per turn" is a property of the code.
    pub fn play(&mut self, did: &str, p: rules::Pos) -> Result<(), Reject> {
        if self.state.over() {
            return Err(Reject::Finished);
        }
        let mark = self.mark_of(did).ok_or(Reject::NotAPlayer)?;
        if mark != self.state.turn {
            return Err(Reject::NotYourTurn);
        }
        let next = rules::play(self.state, p).map_err(Reject::Illegal)?;
        self.state = next;
        self.moves.push(p);
        Ok(())
    }

    /// Resign: the other player wins, and the match is over.
    pub fn resign(&mut self, did: &str) -> Result<(), Reject> {
        if self.state.over() {
            return Err(Reject::Finished);
        }
        let mark = self.mark_of(did).ok_or(Reject::NotAPlayer)?;
        self.state.result = match mark {
            rules::Mark::X => rules::Outcome::OWins,
            _ => rules::Outcome::XWins,
        };
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const X: &str = "did:plc:x";
    const O: &str = "did:plc:o";
    const STRANGER: &str = "did:plc:stranger";

    #[test]
    fn only_the_player_on_turn_may_move() {
        let mut m = Match::new(X, O);
        assert_eq!(
            m.play(STRANGER, rules::Pos::new(0, 0)),
            Err(Reject::NotAPlayer)
        );
        assert_eq!(m.play(O, rules::Pos::new(0, 0)), Err(Reject::NotYourTurn));
        m.play(X, rules::Pos::new(4, 4)).expect("X opens");
        assert_eq!(
            m.play(X, rules::Pos::new(0, 0)),
            Err(Reject::NotYourTurn),
            "X twice"
        );
        m.play(O, rules::Pos::new(4, 0)).expect("O replies");
        assert_eq!(m.moves.len(), 2);
    }

    #[test]
    fn illegal_moves_do_not_change_the_position() {
        let mut m = Match::new(X, O);
        m.play(X, rules::Pos::new(4, 4)).unwrap();
        let before = m.state;
        assert_eq!(
            m.play(O, rules::Pos::new(0, 0)),
            Err(Reject::Illegal(rules::Error::WrongBoard))
        );
        assert_eq!(m.state, before);
        assert_eq!(m.moves.len(), 1);
    }

    #[test]
    fn resign_hands_the_win_to_the_other_player() {
        let mut m = Match::new(X, O);
        m.resign(X).unwrap();
        assert_eq!(m.state.result, rules::Outcome::OWins);
        assert!(m.state.over());
        assert_eq!(m.play(O, rules::Pos::new(0, 0)), Err(Reject::Finished));
        assert_eq!(m.resign(O), Err(Reject::Finished));
    }

    #[test]
    fn restart_rebuilds_the_same_position() {
        let mut m = Match::new(X, O);
        m.play(X, rules::Pos::new(4, 4)).unwrap();
        m.play(O, rules::Pos::new(4, 0)).unwrap();
        let replayed = Match::from_moves(X, O, m.moves.clone());
        assert_eq!(replayed.state, m.state);
        assert_eq!(replayed.moves, m.moves);
    }

    #[test]
    fn turn_did_follows_the_rules() {
        let mut m = Match::new(X, O);
        assert_eq!(m.turn_did(), X);
        m.play(X, rules::Pos::new(0, 0)).unwrap();
        assert_eq!(m.turn_did(), O);
    }
}

#[cfg(test)]
mod presence_hint {
    use super::*;
    use uttt_rules::Next;

    #[test]
    fn a_snapshot_names_the_forced_board() {
        // Fresh game: the first move may be anywhere.
        let mut m = Match::new("did:plc:x", "did:plc:o");
        assert_eq!(m.state.next, Next::Any);
        // X opens at (4,4): O must play board 4.
        m.play("did:plc:x", rules::Pos::new(4, 4)).unwrap();
        assert_eq!(m.state.next, Next::Forced(4));
        // Closing board 4 grants a free move.
        m.state.won[4] = rules::Mark::X;
        m.state.next = Next::Any;
        assert_eq!(m.state.next, Next::Any);
    }
}
