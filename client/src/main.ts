// The browser client. It is deliberately thin: this page renders what the appview
// derived and writes moves into the signed-in account's own repository. It holds no game
// state of its own, and it never asks the server to make a move on its behalf.
import { Agent } from '@atproto/api'
import { BrowserOAuthClient } from '@atproto/oauth-client-browser'

const RULES = 'RULESET-1'
const NSID_GAME = 'net.radiantware.uttt.game'
const NSID_MOVE = 'net.radiantware.uttt.move'
const POLL_MS = 5000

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
  const refresh = async (): Promise<void> => {
    try {
      const state = await fetchGame(gameUri)
      const chainRes = await fetch(
        `${api}/xrpc/net.radiantware.uttt.getChain?game=${encodeURIComponent(gameUri)}`,
      )
      chain = chainRes.ok ? ((await chainRes.json()) as GetChain).moves : []
      const previous = current
      current = state
      if (previous && diverged(previous, state)) {
        showNotice('The board changed while you were playing, so it was refreshed from the repositories.')
      }
      render()
    } catch (err) {
      showNotice(`Could not read the game: ${String((err as Error).message ?? err)}`)
    }
  }
  await refresh()
  window.clearInterval(pollTimer)
  pollTimer = window.setInterval(refresh, POLL_MS)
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
  line.innerHTML = `<strong>${whoTurn(state, game)}</strong> to move · ${describe(state.result)} · ${game.moveCount} moves`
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
      }
      if (playable.has(`${b}:${c}`) && agent) {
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
  if (!agent || !me || !current) return
  const head = chain.at(-1)
  const turn = chain.length
  const record = {
    $type: NSID_MOVE,
    game: current.game.uri,
    turn,
    board,
    cell,
    ...(head ? { prev: { uri: head.uri, cid: head.cid } } : {}),
    createdAt: new Date().toISOString(),
  }
  try {
    await agent.com.atproto.repo.createRecord({ repo: me, collection: NSID_MOVE, record })
  } catch (err) {
    showNotice(`The move was rejected: ${String((err as Error).message ?? err)}`)
    return
  }
  // Optimistic: show it at once, then reconcile against the derived board. If the server
  // disagrees, the next poll replaces this with the truth and says so.
  const cellEl = el('board').children[board]?.children[cell] as HTMLElement | undefined
  if (cellEl) {
    cellEl.classList.add('pending', current.state.turn)
    cellEl.textContent = current.state.turn
  }
  const state = await fetchGame(current.game.uri)
  current = state
  chain = ((await (await fetch(
    `${api}/xrpc/net.radiantware.uttt.getChain?game=${encodeURIComponent(state.game.uri)}`,
  )).json()) as GetChain).moves
  render()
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
