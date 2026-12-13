// The browser client. Sign-in is atproto OAuth; the game itself is a Rivet Actor socket. Your
// moves never touch a repository — the actor decides them and everyone connected sees them at
// once. The repository side is now only receipts (see docs/PLAN-RIVET.md).
import { Agent } from '@atproto/api'
import { BrowserOAuthClient } from '@atproto/oauth-client-browser'
import { createClient } from 'rivetkit/client'

type Snapshot = {
  x: string
  o: string
  you: string
  cells: string
  won: string
  turn: string
  result: string
  moves: number
}
type MoveResponse = { played: boolean; reason?: string | null; snapshot: Snapshot }
type Matched = { match_id: string; role: string; x: string; o: string }

declare global {
  interface Window {
    __UTTT__?: { rivetUrl?: string; rivetToken?: string; aud?: string; lxm?: string; devToken?: string }
  }
}

const config = window.__UTTT__ ?? {}
const api = location.origin
const AUD = config.aud ?? 'did:web:uttt.wickd.xyz#uttt_game'
const LXM = config.lxm ?? 'net.radiantware.uttt.match'

const el = <T extends HTMLElement>(id: string): T => {
  const node = document.getElementById(id)
  if (!node) throw new Error(`missing #${id}`)
  return node as T
}

let client: BrowserOAuthClient
let agent: Agent | null = null
let me: string | null = null
let token: string | null = null
let rivet: any = null
let queueConn: any = null
let matchConn: any = null
let matched: Matched | null = null
let snapshot: Snapshot | null = null
let notice: string | null = null

async function boot(): Promise<void> {
  // The engine client is created when a game starts: it needs a token that is minted per
  // session by the appview, which the page cannot have at boot.

  if (config.devToken) {
    // Local development only: the page is served from a dev server that injects a service
    // token, so there is no OAuth round trip. The DID is read from the token for display;
    // the actor still verifies the signature, so a forged one gets nowhere.
    me = didFromToken(config.devToken)
  } else {
    client = await BrowserOAuthClient.load({
      clientId: `${api}/oauth/client-metadata.json`,
      handleResolver: 'https://bsky.social',
    })
    const result = await client.init()
    if (result?.session) {
      agent = new Agent(result.session)
      me = result.session.did
    }
  }
  el<HTMLFormElement>('sign-in').addEventListener('submit', onSignIn)
  el('start').addEventListener('click', () => {
    startPlaying().catch((err: unknown) => showNotice(`Could not start a game: ${message(err)}`))
  })
  render()
}

async function onSignIn(ev: Event): Promise<void> {
  ev.preventDefault()
  const handle = el<HTMLInputElement>('handle').value.trim()
  if (!handle) return
  try {
    if (!client) throw new Error('sign-in is disabled in this build')
    await client.signIn(handle, { state: randomState() })
  } catch (err) {
    showNotice(`Sign-in failed: ${message(err)}`)
  }
}

async function signOut(): Promise<void> {
  // Revoking picks up a new scope set on the next sign-in; a stale session keeps the old one.
  try {
    if (client && me) await client.revoke(me)
  } finally {
    location.reload()
  }
}

async function startPlaying(): Promise<void> {
  if (!me) {
    showNotice('Sign in first.')
    return
  }
  el('start').setAttribute('disabled', 'true')
  try {
    token = config.devToken ?? (await serviceToken())
    if (!token) throw new Error('the PDS issued no service token')
    await ensureRivetClient()
    queueConn = (rivet as any).queue.getOrCreate(['queue', 'main'], { params: { token } }).connect()
    queueConn.on('matched', (event: Matched) => {
      matched = event
      openMatch(event).catch((err: unknown) => showNotice(`Could not open the match: ${message(err)}`))
    })
    const queued = await queueConn.action({ name: 'enqueue', args: [] })
    if (queued?.waiting) el('waiting').hidden = false
  } catch (err) {
    showNotice(`Could not start a game: ${message(err)}`)
  } finally {
    el('start').removeAttribute('disabled')
  }
}

/// The engine client carries a short-lived token minted by the appview, so it is created when
/// a game starts rather than at boot. Without this the browser has no token at all, and every
/// call fails quietly.
async function ensureRivetClient(): Promise<void> {
  if (rivet) return
  if (!config.rivetUrl) throw new Error('this deployment has no game runtime configured')
  let engineToken = config.rivetToken
  if (!engineToken) {
    const res = await fetch('/api/rivet-token', { method: 'POST' })
    const body = (await res.json().catch(() => ({}))) as { token?: string; message?: string }
    if (!res.ok || !body.token) {
      throw new Error(body.message ?? `the appview refused a game token (HTTP ${res.status})`)
    }
    engineToken = body.token
  }
  rivet = createClient({ endpoint: config.rivetUrl, token: engineToken }) as any
}

async function serviceToken(): Promise<string> {
  if (!agent) throw new Error('not signed in')
  try {
    const res = await agent.com.atproto.server.getServiceAuth({ aud: AUD, lxm: LXM })
    return res.data.token
  } catch (err) {
    // A 401 here usually means the stored access token expired between page loads. Restoring
    // the session refreshes it; retry once before asking the player to sign in again.
    const status = (err as { status?: number }).status
    if (status !== 401) throw err
    const restored = await client.init()
    if (!restored?.session) {
      throw new Error('your session expired — sign out and sign in again')
    }
    agent = new Agent(restored.session)
    me = restored.session.did
    const res = await agent.com.atproto.server.getServiceAuth({ aud: AUD, lxm: LXM })
    return res.data.token
  }
}

async function openMatch(event: Matched): Promise<void> {
  if (!rivet || !token) return
  el('waiting').hidden = true
  matched = event
  matchConn = rivet.match
    .getOrCreate(['match', event.match_id], {
      params: { token },
      createWithInput: { x: event.x, o: event.o },
    })
    .connect()
  matchConn.on('state', (state: { cells: string; won: string; turn: string; result: string; moves: number }) => {
    if (!snapshot) return
    snapshot = { ...snapshot, ...state }
    renderBoard()
  })
  const joined: Snapshot = await matchConn.action({ name: 'join', args: [] })
  snapshot = joined
  render()
}

async function play(board: number, cell: number): Promise<void> {
  if (!matchConn || !snapshot || snapshot.result !== 'ongoing') return
  if (snapshot.turn !== snapshot.you) return
  el('board').classList.add('busy')
  try {
    const res: MoveResponse = await matchConn.action({ name: 'move', args: [{ board, cell }] })
    snapshot = res.snapshot
    if (!res.played) showNotice(res.reason ?? 'that move was refused')
  } catch (err) {
    showNotice(`The move failed: ${message(err)}`)
  } finally {
    el('board').classList.remove('busy')
    render()
  }
}

function render(): void {
  const who = el('who')
  who.textContent = ''
  if (me) {
    who.append(document.createTextNode(`signed in as ${me} · `))
    const out = document.createElement('button')
    out.type = 'button'
    out.className = 'linkish'
    out.textContent = 'sign out'
    out.addEventListener('click', () => void signOut())
    who.append(out)
  }
  el('signed-out').hidden = Boolean(me)
  el('lobby').hidden = !me || Boolean(snapshot)
  el('table').hidden = !snapshot
  el('start').hidden = !me || Boolean(snapshot)
  if (snapshot) renderBoard()
}

function renderBoard(): void {
  if (!snapshot) return
  const status = el('status')
  status.textContent = ''
  if (notice) {
    const line = document.createElement('div')
    line.className = 'notice'
    line.textContent = notice
    status.append(line)
  }
  const line = document.createElement('span')
  if (snapshot.result !== 'ongoing') {
    line.textContent = describe(snapshot.result)
  } else if (snapshot.turn === snapshot.you) {
    line.innerHTML = '<strong>your move</strong>'
  } else {
    line.textContent = 'waiting for the other player'
  }
  line.append(document.createTextNode(` · ${snapshot.moves} moves · you are ${snapshot.you}`))
  status.append(line)

  const board = el('board')
  board.textContent = ''
  const mine = snapshot.turn === snapshot.you && snapshot.result === 'ongoing'
  for (let b = 0; b < 9; b++) {
    const sub = document.createElement('div')
    sub.className = 'sub'
    const winner = snapshot.won[b]
    if (winner && winner !== '.') {
      sub.classList.add('won')
      sub.dataset.winner = winner
    }
    for (let c = 0; c < 9; c++) {
      const cell = document.createElement('button')
      cell.type = 'button'
      cell.className = 'cell'
      const mark = snapshot.cells[b * 9 + c]
      if (mark === 'X' || mark === 'O') {
        cell.classList.add(mark)
        cell.textContent = mark
      }
      if (mine) {
        cell.addEventListener('click', () => void play(b, c))
      } else {
        cell.disabled = true
      }
      sub.append(cell)
    }
    board.append(sub)
  }
}

function describe(result: string): string {
  if (result === 'xWins') return 'X wins'
  if (result === 'oWins') return 'O wins'
  if (result === 'draw') return 'draw'
  return 'in play'
}

function showNotice(text: string): void {
  notice = text
  renderBoard()
  window.setTimeout(() => {
    notice = null
    renderBoard()
  }, 8000)
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function didFromToken(token: string): string | null {
  try {
    const payload = token.split('.')[1] ?? ''
    const json = atob(payload.replace(/-/g, '+').replace(/_/g, '/'))
    return (JSON.parse(json) as { iss?: string }).iss ?? null
  } catch {
    return null
  }
}

function randomState(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

boot().catch((err: unknown) => {
  const box = document.getElementById('notice')
  if (box) {
    box.hidden = false
    box.textContent = `Could not start: ${message(err)}`
  }
  console.error(err)
})

console.info('uttt client (rivet) loaded')
