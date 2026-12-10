// The browser client. It is deliberately thin: this page renders what the appview
// derived and writes moves into the signed-in account's own repository. It holds no game
// state of its own, and it never asks the server to make a move on its behalf.
import { Agent } from '@atproto/api'
import { BrowserOAuthClient } from '@atproto/oauth-client-browser'

const RULES = 'RULESET-1'
const NSID_GAME = 'net.radiantware.uttt.game'
const NSID_MOVE = 'net.radiantware.uttt.move'
const POLL_MS = 2000

type Move = { board: number; cell: number }
type GameView = {
  uri: string; challenger: string; opponent: string; createdAt: string
  status: 'open' | 'finished' | 'abandoned' | 'disputed'; moveCount: number
  lastMoveAt?: string
}
type StateView = {
  cells: string; won: string; turn: 'X' | 'O'
  next: { $type: string; any?: boolean; board?: number }
  result: 'ongoing' | 'xWins' | 'oWins' | 'draw'
}
type ChainMove = { uri: string; cid: string; prev?: { uri: string; cid: string }; author: string
  turn: number; board: number; cell: number; createdAt: string }
type GetGame = { game: GameView; state: StateView; legal: Move[]; yourTurn?: boolean }
type GetChain = { game: string; moves: ChainMove[] }

const api = location.origin
const el = <T extends HTMLElement>(id: string): T => {
  const node = document.getElementById(id)
  if (!node) throw new Error(`missing #${id}`)
  return node as T
}

let client: BrowserOAuthClient
let agent: Agent | null = null
let me: string | null = null
let current: GetGame | null = null
let chain: ChainMove[] = []
let pollTimer: number | undefined
// A move is written to the repository immediately, but this page only learns about it when
// the indexer has seen it. Until then the derived board still says it is your turn, and a
// second click would write a second move citing the same predecessor — which is a fork, and
// a fork is frozen. So one move is in flight at a time, and the board is read-only until the
// index catches up.
let inFlight: { turn: number; board: number; cell: number } | null = null
// The move just written, drawn locally so the board responds immediately. It is replaced by
// the server's version as soon as the index reports it, and it is only ever drawn over an
// empty cell, so it cannot disagree with the truth for long.
let pendingCell: { board: number; cell: number; mark: 'X' | 'O' } | null = null

async function boot(): Promise<void> {
  client = await BrowserOAuthClient.load({
    clientId: `${api}/client-metadata.json`,
    handleResolver: 'https://bsky.social',
  })
  const result = await client.init()
  if (result?.session) {
    agent = new Agent(result.session)
    me = result.session.did
  }
  el<HTMLFormElement>('sign-in').addEventListener('submit', onSignIn)
  el<HTMLFormElement>('new-game').addEventListener('submit', onNewGame)
  renderWho()
  await route()
}

function renderWho(): void {
  const who = el('who')
  who.textContent = ''
  if (!me) {
    el('signed-out').hidden = false
    el('lobby').hidden = true
    el('table').hidden = true
    return
  }
  const handle = document.createElement('span')
  handle.textContent = `signed in as ${me}`
  const out = document.createElement('a')
  out.href = '#'
  out.textContent = 'sign out'
  out.onclick = async (ev) => {
    ev.preventDefault()
    if (me) await client.revoke(me)
    location.href = '/'
  }
  who.append(handle, document.createTextNode(' · '), out)
  el('signed-out').hidden = true
}

async function onSignIn(ev: Event): Promise<void> {
  ev.preventDefault()
  const handle = el<HTMLInputElement>('handle').value.trim()
  if (!handle) return
  try {
    await client.signIn(handle, { state: randomState() })
  } catch (err) {
    showNotice(`Sign-in failed: ${String((err as Error).message ?? err)}`)
  }
}

function randomState(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

async function route(): Promise<void> {
  const params = new URLSearchParams(location.search)
  const game = params.get('game')
  if (game) return showTable(game)
  if (!me) return
  el('lobby').hidden = false
  await listGames()
}

async function listGames(): Promise<void> {
  const list = el<HTMLUListElement>('games')
  list.textContent = ''
  if (!me) return
  const res = await fetch(`${api}/xrpc/net.radiantware.uttt.listMyGames?actor=${encodeURIComponent(me)}`)
  if (!res.ok) return
  const body = (await res.json()) as { games: { game: GameView; yourTurn?: boolean }[] }
  if (body.games.length === 0) {
    const li = document.createElement('li')
    li.className = 'meta'
    li.textContent = 'No games yet. Challenge someone above.'
    list.append(li)
    return
  }
  for (const { game, yourTurn } of body.games) {
    const li = document.createElement('li')
    const a = document.createElement('a')
    a.href = `?game=${encodeURIComponent(game.uri)}`
    const left = document.createElement('span')
    left.textContent = `${short(game.challenger)} vs ${short(game.opponent)}`
    const right = document.createElement('span')
    right.className = 'meta'
    right.textContent = yourTurn ? 'your turn' : game.status
    a.append(left, right)
    li.append(a)
    list.append(li)
  }
}

async function onNewGame(ev: Event): Promise<void> {
  ev.preventDefault()
  if (!agent || !me) return
  const handle = el<HTMLInputElement>('opponent').value.trim()
  if (!handle) return
  try {
    const resolved = await fetch(
      `https://public.api.bsky.app/xrpc/com.atproto.identity.resolveHandle?handle=${encodeURIComponent(handle)}`,
    )
    if (!resolved.ok) throw new Error(`could not resolve ${handle}`)
    const { did } = (await resolved.json()) as { did: string }
    if (did === me) throw new Error('that is you')
    const res = await agent.com.atproto.repo.createRecord({
      repo: me,
      collection: NSID_GAME,
      record: { $type: NSID_GAME, opponent: did, createdAt: new Date().toISOString() },
    })
    location.href = `?game=${encodeURIComponent(res.data.uri)}`
  } catch (err) {
    showNotice(`Could not create the game: ${String((err as Error).message ?? err)}`)
  }
}

async function showTable(gameUri: string): Promise<void> {
  el('table').hidden = false
  el('lobby').hidden = true

  const refresh = async (): Promise<boolean> => {
    try {
      const next = await fetchGame(gameUri)
      chain = await fetchChain(gameUri)
      const previous = current
      current = next
      if (previous && diverged(previous, next)) {
        showNotice('The board changed while you were playing, so it was refreshed from the repositories.')
      }
      render()
      return true
    } catch {
      return false
    }
  }

  // The game record lives in a repository, and this page can only show it once the indexer
  // has seen it: usually a second, occasionally longer. Waiting quietly beats an error.
  if (!(await refresh())) {
    el('status').textContent = 'Waiting for the game to appear in the index…'
    const deadline = Date.now() + 20000
    while (!(await refresh()) && Date.now() < deadline) await sleep(700)
    if (!current || current.game.uri !== gameUri) {
      showNotice('The game is in your repository, but the index has not caught up yet. Reload in a moment.')
      return
    }
  }
  window.clearInterval(pollTimer)
  pollTimer = window.setInterval(() => void refresh(), POLL_MS)
}

async function fetchGame(gameUri: string): Promise<GetGame> {
  const viewer = me ? `&viewer=${encodeURIComponent(me)}` : ''
  const res = await fetch(
    `${api}/xrpc/net.radiantware.uttt.getGame?game=${encodeURIComponent(gameUri)}${viewer}`,
  )
  if (!res.ok) {
    const body = (await res.json().catch(() => ({}))) as { error?: string; message?: string }
    throw new Error(body.error ? `${body.error}: ${body.message ?? ''}` : `HTTP ${res.status}`)
  }
  return (await res.json()) as GetGame
}

function diverged(before: GetGame, after: GetGame): boolean {
  return before.game.moveCount < after.game.moveCount || before.state.turn !== after.state.turn
}

function render(): void {
  if (!current) return
  const { game, state, legal } = current
  const status = el('status')
  status.textContent = ''
  const line = document.createElement('span')
  if (inFlight) {
    line.textContent = 'Your move is written. Waiting for the network to catch up…'
  } else {
    line.innerHTML = `<strong>${whoTurn(state, game)}</strong> to move · ${describe(state.result)} · ${game.moveCount} moves`
  }
  status.append(line)

  const playable = new Set(legal.map((m) => `${m.board}:${m.cell}`))
  const forced = state.next.board
  const board = el('board')
  board.textContent = ''
  for (let b = 0; b < 9; b++) {
    const sub = document.createElement('div')
    sub.className = 'sub'
    if (game.status === 'open' && (forced === undefined || forced === b) && playable.size > 0) {
      sub.classList.add('active')
    }
    const winner = state.won[b]
    if (winner && winner !== '.') {
      sub.classList.add('won')
      sub.dataset.winner = winner
    }
    for (let c = 0; c < 9; c++) {
      const cell = document.createElement('button')
      cell.type = 'button'
      cell.className = 'cell'
      const mark = state.cells[b * 9 + c]
      if (mark === 'X' || mark === 'O') {
        cell.classList.add(mark)
        cell.textContent = mark
      } else if (pendingCell && pendingCell.board === b && pendingCell.cell === c) {
        cell.classList.add(pendingCell.mark, 'pending')
        cell.textContent = pendingCell.mark
      }
      if (playable.has(`${b}:${c}`) && agent && !inFlight) {
        cell.classList.add('playable')
        cell.addEventListener('click', () => void play(b, c))
      } else {
        cell.disabled = true
      }
      sub.append(cell)
    }
    board.append(sub)
  }

  const chainEl = el('chain')
  const head = chain.at(-1)
  chainEl.textContent = head
    ? `chain head ${head.cid} (turn ${head.turn}), ${chain.length} links`
    : 'no moves yet'
  if (!agent) {
    const signIn = document.createElement('a')
    signIn.href = '/'
    signIn.textContent = 'Sign in to play.'
    chainEl.append(document.createTextNode(' · '), signIn)
  }
}

async function play(board: number, cell: number): Promise<void> {
  if (!agent || !me || !current || inFlight) return
  const head = chain.at(-1)
  const turn = chain.length
  const createdAt = new Date().toISOString()
  inFlight = { turn, board, cell }
  pendingCell = { board, cell, mark: current.state.turn }
  render() // lock the board before the first await, so a second click cannot slip in

  try {
    const res = await agent.com.atproto.repo.createRecord({
      repo: me,
      collection: NSID_MOVE,
      record: {
        $type: NSID_MOVE,
        game: current.game.uri,
        turn,
        board,
        cell,
        ...(head ? { prev: { uri: head.uri, cid: head.cid } } : {}),
        createdAt,
      },
    })
    chain = [
      ...chain,
      {
        uri: res.data.uri,
        cid: res.data.cid,
        ...(head ? { prev: { uri: head.uri, cid: head.cid } } : {}),
        author: me,
        turn,
        board,
        cell,
        createdAt,
      },
    ]
    await waitForIndex(turn + 1)
  } catch (err) {
    showNotice(`The move was not written: ${String((err as Error).message ?? err)}`)
  } finally {
    inFlight = null
    // Keep drawing the move until the server agrees it exists; once it does, the derived
    // board owns that cell.
    if (current && current.state.cells[board * 9 + cell] !== '.') pendingCell = null
    render()
  }
}

// waitForIndex polls until the derived board has at least `moves` moves, which is how this
// page learns that the indexer has caught up with what was just written.
async function waitForIndex(moves: number): Promise<void> {
  const deadline = Date.now() + 20000
  while (Date.now() < deadline) {
    try {
      const next = await fetchGame(current?.game.uri ?? "")
      if (next.game.moveCount >= moves) {
        current = next
        chain = await fetchChain(next.game.uri)
        return
      }
    } catch {
      // not indexed yet: keep waiting rather than reporting an error
    }
    await sleep(600)
  }
  showNotice('Your move is in your repository, but the index has not caught up yet. It will appear here shortly.')
}

async function fetchChain(gameUri: string): Promise<ChainMove[]> {
  const res = await fetch(`${api}/xrpc/net.radiantware.uttt.getChain?game=${encodeURIComponent(gameUri)}`)
  return res.ok ? ((await res.json()) as GetChain).moves : []
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, ms))
}

function whoTurn(state: StateView, game: GameView): string {
  if (state.result !== 'ongoing') return 'nobody'
  const player = state.turn === 'X' ? game.challenger : game.opponent
  return short(player) + (me && player === me ? ' (you)' : '')
}

function describe(result: StateView['result']): string {
  switch (result) {
    case 'xWins': return 'X wins'
    case 'oWins': return 'O wins'
    case 'draw': return 'draw'
    default: return 'in play'
  }
}

function short(did: string): string {
  return did.length > 16 ? `${did.slice(0, 8)}…${did.slice(-4)}` : did
}

function showNotice(message: string): void {
  const notice = el('notice')
  notice.textContent = message
  notice.hidden = false
  window.setTimeout(() => { notice.hidden = true }, 8000)
}

boot().catch((err: unknown) => {
  // The page must never fail silently: a client that cannot start has to say so where the
  // user can see it, not in a console nobody opens.
  showNotice(`Could not start: ${String((err as Error).message ?? err)}`)
  console.error(err)
})

console.info(`uttt client loaded (${RULES})`)
