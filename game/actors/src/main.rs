//! Serve the game actors. One `match` actor per game, keyed by match id.

use anyhow::Result;

#[tokio::main]
async fn main() -> Result<()> {
    uttt_actors::registry().start().await
}
