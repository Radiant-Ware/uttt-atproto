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
  /** RULESET-1 fingerprint of the position: what a result receipt names. */
  transcript: string
  /** The actor's signature over the receipt, once the match is over. */
  receipt?: string | null
  /** The sub-board the player to move must use; absent means a free move. */
  next_board?: number | null
  x_online: boolean
  o_online: boolean
}
type Presence = { x_online: boolean; o_online: boolean }
type MoveResponse = { played: boolean; reason?: string | null; snapshot: Snapshot }
type Matched = { match_id: string; role: string; x: string; o: string }
type Profile = {
  actor: string
  rating: number
  games: number
  wins: number
  losses: number
  draws: number
  unconfirmed: number
  flagged: number
}
type HistoryEntry = {
  uri: string
  match: string
  opponent: string
  role: string
  outcome: string
  moves: number
  transcript: string
  endedAt: string
  status: string
}
type LeaderRow = { actor: string; rating: number; games: number }
/** One row of the login page's typeahead. */
type Suggestion = { did: string; handle: string; displayName?: string }
/** What we know about how to name an account. */
type ProfileName = { did: string; handle?: string; displayName?: string }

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
// The match this browser was last in, so a player who closed or reloaded can come back.
const RESUME_KEY = 'uttt.match'
let resumable: Matched | null = null
// Your own move, drawn locally until the actor's position includes it.
let pendingCell: { board: number; cell: number; mark: 'X' | 'O' } | null = null
let inFlight: { turn: number; board: number; cell: number } | null = null
// Names, by DID, from /api/profiles. `asked` keeps a failing lookup from being retried on
// every render — a name is a nicety and must not become a request loop.
const names = new Map<string, ProfileName>()
const askedForName = new Set<string>()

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
      // v2 of the client document: identity plus the one repo write a receipt needs. A new
      // path, because the PDS caches a client document by client_id and keeps refusing a
      // scope the cached copy does not declare.
      clientId: `${api}/oauth/v2/client-metadata.json`,
      handleResolver: 'https://bsky.social',
    })
    const result = await client.init()
    if (result?.session) {
      agent = new Agent(result.session)
      me = result.session.did
    }
  }
  resumable = loadResume()
  // A receipt queued in an earlier visit (closed tab, expired token) goes out now.
  void flushOutbox()
  void refreshCommunity()
  el<HTMLFormElement>('sign-in').addEventListener('submit', onSignIn)
  // Picking an account on the login page means signing in as it.
  attachTypeahead('handle', 'handle-suggestions', () => {
    el<HTMLFormElement>('sign-in').requestSubmit()
  })
  el<HTMLFormElement>('challenge-form').addEventListener('submit', onChallenge)
  // Picking an account in the challenge form means challenging it.
  attachTypeahead('challenge-handle', 'challenge-suggestions', (s) => {
    el<HTMLInputElement>('challenge-handle').value = s.handle
    el<HTMLFormElement>('challenge-form').requestSubmit()
  })
  if (me) void ensureQueue().catch(() => undefined)
  el('resume').addEventListener('click', () => {
    if (!resumable) return
    el('resume').setAttribute('disabled', 'true')
    openMatch(resumable)
      .catch((err: unknown) => {
        clearResume()
        showNotice(`Could not resume: ${message(err)}`)
      })
      .finally(() => {
        el('resume').removeAttribute('disabled')
        render()
      })
  })
  el('withdraw').addEventListener('click', () => void withdrawChallenge())
  el('rematch').addEventListener('click', () => void rematch())
  el('leave-table').addEventListener('click', () => leaveTable())
  el('resign').addEventListener('click', () => void resignMatch())
  el('start').addEventListener('click', () => {
    startPlaying().catch((err: unknown) => showNotice(`Could not start a game: ${message(err)}`))
  })
  render()
}

/// A DID is an identity, not a search term: there is nothing to suggest, and the query would
/// hand the identifier to someone else's search engine for no reason.
function looksLikeDID(value: string): boolean {
  return /^did:[a-z]+:/i.test(value)
}

/// Bind a typeahead to one input and one list. Both places that ask for an account — signing
/// in, and challenging somebody — want the same behaviour, so it lives in one function.
function attachTypeahead(inputId: string, listId: string, choose: (s: Suggestion) => void): void {
  const input = el<HTMLInputElement>(inputId)
  const list = el<HTMLUListElement>(listId)
  let items: Suggestion[] = []
  let active = -1
  let timer: number | null = null

  const hide = (): void => {
    items = []
    active = -1
    list.hidden = true
    list.textContent = ''
    input.setAttribute('aria-expanded', 'false')
  }

  const render = (): void => {
    list.textContent = ''
    if (items.length === 0) {
      hide()
      return
    }
    items.forEach((s, i) => {
      const li = document.createElement('li')
      li.id = `${listId}-${i}`
      li.setAttribute('role', 'option')
      li.setAttribute('aria-selected', i === active ? 'true' : 'false')
      const handle = document.createElement('span')
      handle.className = 'handle'
      handle.textContent = s.handle
      li.append(handle)
      if (s.displayName) {
        const name = document.createElement('span')
        name.className = 'name'
        name.textContent = s.displayName
        li.append(name)
      }
      // mousedown, not click: the input's blur fires first and would take the row away.
      li.addEventListener('mousedown', (ev) => {
        ev.preventDefault()
        input.value = s.handle
        hide()
        choose(s)
      })
      list.append(li)
    })
    list.hidden = false
    input.setAttribute('aria-expanded', 'true')
    const current = document.getElementById(`${listId}-${active}`)
    if (current) current.scrollIntoView({ block: 'nearest' })
  }

  const fetchFor = async (query: string): Promise<void> => {
    try {
      const res = await fetch(`/api/handle-suggest?q=${encodeURIComponent(query)}`)
      if (!res.ok) return hide()
      const body = (await res.json()) as { actors?: Suggestion[] }
      // The answer may arrive after more typing; only show it if it still matches.
      if (input.value.trim() !== query || looksLikeDID(query)) return hide()
      items = body.actors ?? []
      active = -1
      render()
    } catch {
      // Suggestions are a convenience; a failure is silence, not an error message.
      hide()
    }
  }

  input.addEventListener('input', () => {
    const value = input.value.trim()
    if (timer !== null) window.clearTimeout(timer)
    if (value.length < 2 || looksLikeDID(value)) return hide()
    timer = window.setTimeout(() => void fetchFor(value), 180)
  })
  input.addEventListener('keydown', (ev: KeyboardEvent) => {
    if (ev.key === 'ArrowDown' && items.length > 0) {
      ev.preventDefault()
      active = (active + 1) % items.length
      render()
      return
    }
    if (ev.key === 'ArrowUp' && items.length > 0) {
      ev.preventDefault()
      active = (active - 1 + items.length) % items.length
      render()
      return
    }
    if (ev.key === 'Escape') return hide()
    const chosen = active >= 0 ? items[active] : undefined
    if (ev.key === 'Enter' && chosen) {
      ev.preventDefault()
      input.value = chosen.handle
      hide()
      choose(chosen)
    }
  })
  // Leaving the field closes the list, but not before a mousedown on a row has been handled.
  input.addEventListener('blur', () => window.setTimeout(hide, 120))
  input.addEventListener('focus', () => {
    if (items.length > 0) render()
  })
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

/// One invitation, as this player sees it in the lobby.
type Invitation = { id: string; from: string }
let invitations: Invitation[] = []
// The invitation this player is waiting on, so the lobby can say who it is for and offer to
// withdraw it.
let sentChallenge: { id: string; to: string } | null = null
let inviteTimer: number | null = null

/// The queue connection stays open while the lobby is on screen: it is how a challenge
/// arrives, and how a match is handed over. `matched` can fire at any moment.
async function ensureQueue(): Promise<any> {
  await ensureSession()
  if (queueConn) return queueConn
  queueConn = (rivet as any).queue.getOrCreate(['queue', 'main'], { params: { token } }).connect()
  queueConn.on('matched', (event: Matched) => {
    // Being in a match means you are not looking for one. A pairing that arrives while a
    // game is ongoing is ignored rather than yanking the player out of it.
    if (snapshot && snapshot.result === 'ongoing') return
    sentChallenge = null
    invitations = []
    matched = event
    openMatch(event).catch((err: unknown) => showNotice(`Could not open the match: ${message(err)}`))
  })
  queueConn.on('challenged', (...args: unknown[]) => {
    const event = (Array.isArray(args[0]) ? args[0][0] : args[0]) as { id: string; from: string }
    if (!event?.id) return
    if (!invitations.some((i) => i.id === event.id)) invitations = [...invitations, event]
    render()
    void hydrateNames([event.from])
  })
  void refreshInvitations()
  // Events are the fast path, not the only one: a reload leaves a dead socket listed for a
  // moment, and an invitation sent in that window would otherwise never be seen.
  if (inviteTimer === null) {
    inviteTimer = window.setInterval(() => {
      if (!snapshot && me) void refreshInvitations()
    }, 8000)
  }
  return queueConn
}

async function refreshInvitations(): Promise<void> {
  if (!queueConn) return
  try {
    const list: Invitation[] = await queueConn.action({ name: 'pending', args: [] })
    invitations = Array.isArray(list) ? list : []
    render()
    void hydrateNames(invitations.map((i) => i.from))
  } catch {
    // The lobby still works without its invitation list.
  }
}

/// A challenge needs a DID. A handle is resolved with the player's own session first: it is
/// their PDS doing the resolving, so nobody else learns who they are about to play.
async function didFor(value: string): Promise<string> {
  if (looksLikeDID(value)) return value
  if (!agent) throw new Error('sign in again to challenge someone by handle')
  const res = await agent.com.atproto.identity.resolveHandle({ handle: value })
  if (!res?.data?.did) throw new Error(`could not resolve ${value}`)
  return res.data.did
}

/// Invite a DID to a match. Used by the challenge form and by the rematch button, which is the
/// same invitation to the same opponent.
async function sendChallenge(to: string): Promise<boolean> {
  if (!me) return false
  if (to === me) throw new Error('that is you')
  const conn = await ensureQueue()
  const res = await conn.action({ name: 'challenge', args: [{ to }] })
  if (res?.waiting && res.id) {
    sentChallenge = { id: res.id, to }
    void hydrateNames([to])
    void pollChallenge(res.id, to)
    return true
  }
  // The other player was already waiting, or had challenged us: a match came back instead.
  return false
}

async function onChallenge(ev: Event): Promise<void> {
  ev.preventDefault()
  if (!me) return
  const input = el<HTMLInputElement>('challenge-handle')
  const value = input.value.trim()
  if (!value) return
  el<HTMLButtonElement>('challenge-button').setAttribute('disabled', 'true')
  try {
    const to = await didFor(value)
    await sendChallenge(to)
    input.value = ''
  } catch (err) {
    showNotice(`Could not send the challenge: ${message(err)}`)
  } finally {
    el<HTMLButtonElement>('challenge-button').removeAttribute('disabled')
    render()
  }
}

/// Give the match up. The actor knew how; the page never offered it.
async function resignMatch(): Promise<void> {
  if (!matchConn || !snapshot || snapshot.result !== 'ongoing') return
  el<HTMLButtonElement>('resign').setAttribute('disabled', 'true')
  try {
    const res: MoveResponse = await matchConn.action({ name: 'resign', args: [] })
    if (res?.snapshot) snapshot = res.snapshot
    if (!res?.played) showNotice(res?.reason ?? 'the resignation was refused')
  } catch (err) {
    showNotice(`Could not resign: ${message(err)}`)
  } finally {
    el<HTMLButtonElement>('resign').removeAttribute('disabled')
    render()
  }
}

/// Ask the player on the other side of the finished match for another one.
async function rematch(): Promise<void> {
  const opponent = opponentOf()
  if (!opponent) return
  el<HTMLButtonElement>('rematch').setAttribute('disabled', 'true')
  try {
    const waiting = await sendChallenge(opponent)
    if (!waiting) showNotice('They were already looking for a game — the rematch should open.')
  } catch (err) {
    showNotice(`Could not ask for a rematch: ${message(err)}`)
  } finally {
    el<HTMLButtonElement>('rematch').removeAttribute('disabled')
    render()
  }
}

/// Leave the finished table. The match is over; the lobby is where the next one starts.
function leaveTable(): void {
  if (matchConn) {
    try {
      matchConn.close?.()
    } catch {
      // the socket may already be gone
    }
  }
  matchConn = null
  snapshot = null
  matched = null
  pendingCell = null
  inFlight = null
  clearResume()
  render()
  void ensureQueue().catch(() => undefined)
}

/// The DID on the other side of the match on screen.
function opponentOf(): string | null {
  if (!snapshot || !me) return null
  return snapshot.you === 'X' ? snapshot.o : snapshot.x
}

async function answerChallenge(id: string, accept: boolean): Promise<void> {
  if (!queueConn) return
  try {
    if (accept) {
      const res = await queueConn.action({ name: 'accept', args: [{ id }] })
      invitations = invitations.filter((i) => i.id !== id)
      if (!res?.match_id) showNotice('The challenge could not be accepted.')
      // The `matched` event does the rest.
    } else {
      await queueConn.action({ name: 'decline', args: [{ id }] })
      invitations = invitations.filter((i) => i.id !== id)
    }
  } catch (err) {
    showNotice(`Could not answer the challenge: ${message(err)}`)
  } finally {
    render()
  }
}

/// Ask whether the invitation this player sent has been accepted. The `matched` event is the
/// fast path; this is the one that survives a reload, a sleeping actor, or a dead socket.
async function pollChallenge(id: string, to: string): Promise<void> {
  for (let i = 0; i < 100; i++) {
    await new Promise((r) => window.setTimeout(r, 3000))
    if (!sentChallenge || sentChallenge.id !== id) return
    if (!queueConn) return
    try {
      const res = await queueConn.action({ name: 'status', args: [{ id }] })
      if (res?.match_id && res.x && res.o) {
        sentChallenge = null
        // The `matched` event carries all of this; a lost event does not have to.
        matched = { match_id: res.match_id, role: res.x === me ? 'X' : 'O', x: res.x, o: res.o }
        await openMatch(matched)
        return
      }
      if (res && res.open === false) {
        // Expired or withdrawn.
        sentChallenge = null
        render()
        return
      }
    } catch {
      return
    }
  }
}

async function withdrawChallenge(): Promise<void> {
  if (!sentChallenge || !queueConn) return
  try {
    await queueConn.action({ name: 'decline', args: [{ id: sentChallenge.id }] })
  } finally {
    sentChallenge = null
    render()
  }
}

async function startPlaying(): Promise<void> {
  if (!me) {
    showNotice('Sign in first.')
    return
  }
  el('start').setAttribute('disabled', 'true')
  try {
    const conn = await ensureQueue()
    const queued = await conn.action({ name: 'enqueue', args: [] })
    if (queued?.waiting) el('waiting').hidden = false
  } catch (err) {
    showNotice(`Could not start a game: ${message(err)}`)
  } finally {
    el('start').removeAttribute('disabled')
  }
}

/// Identity, token and engine client, resolved once per page load. Both starting and resuming
/// go through here — resuming used to skip it and silently return because `token` was unset.
async function ensureSession(): Promise<void> {
  if (!me) throw new Error('sign in first')
  if (!token) token = config.devToken ?? (await serviceToken())
  await ensureRivetClient()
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
  await ensureSession()
  if (!rivet || !token) throw new Error('the game runtime is not ready')
  // Leave the queue: a player who is in a match must not still be waiting to be paired into
  // another one.
  if (queueConn) {
    try {
      await queueConn.action({ name: 'leave', args: [] })
    } catch {
      // the queue connection may already be gone; that is fine
    }
    queueConn = null
  }
  el('waiting').hidden = true
  matched = event
  void hydrateNames([event.x, event.o])
  matchConn = rivet.match
    .getOrCreate(['match', event.match_id], {
      params: { token },
      createWithInput: { match_id: event.match_id, x: event.x, o: event.o },
    })
    .connect()
  // Actor events arrive as argument lists; a handler that spreads the raw array would set
  // nothing at all, which reads as "the opponent left" forever.
  matchConn.on('state', (...args: unknown[]) => {
    if (!snapshot) return
    const state = (Array.isArray(args[0]) ? args[0][0] : args[0]) as Partial<Snapshot>
    const wasOngoing = snapshot.result === 'ongoing'
    snapshot = { ...snapshot, ...state }
    renderBoard()
    // The match is over: back to the lobby, which is where an invitation can reach us again.
    if (wasOngoing && state.result && state.result !== 'ongoing') {
      queueConn = null
      void ensureQueue().catch(() => undefined)
    }
    void publishResult()
  })
  matchConn.on('presence', (...args: unknown[]) => {
    if (!snapshot) return
    const presence = (Array.isArray(args[0]) ? args[0][0] : args[0]) as Presence
    snapshot = { ...snapshot, ...presence }
    renderBoard()
  })
  const joined: Snapshot = await matchConn.action({ name: 'join', args: [] })
  snapshot = joined
  saveResume(event)
  if (joined.result !== 'ongoing') clearResume()
  render()
  void publishResult()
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

function saveResume(event: Matched): void {
  try {
    localStorage.setItem(RESUME_KEY, JSON.stringify(event))
  } catch {
    // storage may be unavailable in private modes; resuming is a convenience, not a promise
  }
  resumable = event
}

function loadResume(): Matched | null {
  try {
    const raw = localStorage.getItem(RESUME_KEY)
    return raw ? (JSON.parse(raw) as Matched) : null
  } catch {
    return null
  }
}

function clearResume(): void {
  try {
    localStorage.removeItem(RESUME_KEY)
  } catch {
    // ignore
  }
  resumable = null
}

/// A receipt: one record in the player's own repository saying what happened. It is
/// evidence, not authority — the actor decided the match — so a failure here never blocks
/// the game. A durable outbox means a closed tab or an expired token costs nothing.
type Receipt = {
  $type: 'net.radiantware.uttt.result'
  match: string
  opponent: string
  role: 'X' | 'O'
  outcome: string
  moves: number
  transcript: string
  endedAt: string
  signature?: string
}

const COLLECTION_RESULT = 'net.radiantware.uttt.result'
const OUTBOX_KEY = 'uttt.outbox'
/// The outbox is keyed by author: signing in as someone else on the same browser must not
/// publish the previous player's receipt into the new player's repository.
type Queued = { author: string; receipt: Receipt }
const attempted = new Set<string>()
const published = new Set<string>()

function receiptFor(snap: Snapshot): Receipt | null {
  if (!matched || snap.result === 'ongoing') return null
  if (snap.you !== 'X' && snap.you !== 'O') return null
  if (!snap.transcript) return null
  return {
    $type: COLLECTION_RESULT,
    match: matched.match_id,
    opponent: snap.you === 'X' ? snap.o : snap.x,
    role: snap.you,
    outcome: snap.result,
    moves: snap.moves,
    transcript: snap.transcript,
    endedAt: new Date().toISOString(),
    ...(snap.receipt ? { signature: snap.receipt } : {}),
  }
}

function readOutbox(): Queued[] {
  try {
    const raw = localStorage.getItem(OUTBOX_KEY)
    const list = raw ? (JSON.parse(raw) as Queued[]) : []
    return Array.isArray(list) ? list.filter((e) => e && e.author && e.receipt) : []
  } catch {
    return []
  }
}

function writeOutbox(list: Queued[]): void {
  try {
    localStorage.setItem(OUTBOX_KEY, JSON.stringify(list))
  } catch {
    // storage may be unavailable; the write below is still attempted once
  }
}

/// Keep one receipt per match, so returning to a finished game cannot queue a second one.
function enqueueReceipt(author: string, receipt: Receipt): void {
  const list = readOutbox().filter((e) => e.receipt.match !== receipt.match)
  list.push({ author, receipt })
  writeOutbox(list)
}

/// Publish everything queued. The record key is the match id, so a retry overwrites this
/// player's own receipt instead of adding another to their repository.
async function flushOutbox(): Promise<void> {
  if (!agent || !me) return
  for (;;) {
    const list = readOutbox()
    if (list.length === 0) return
    const queued = list[0]
    if (!queued) return
    if (queued.author !== me) {
      // Someone else's receipt; leave it for them and move on rather than writing it here.
      writeOutbox(readOutbox().filter((e) => e.receipt.match !== queued.receipt.match))
      continue
    }
    const receipt = queued.receipt
    try {
      await agent.com.atproto.repo.putRecord({
        repo: me,
        collection: COLLECTION_RESULT,
        rkey: receipt.match,
        record: receipt,
      })
      writeOutbox(readOutbox().filter((e) => e.receipt.match !== receipt.match))
      published.add(receipt.match)
      renderBoard()
      // The rating and the leaderboard moved with that record.
      void refreshCommunity()
    } catch (err) {
      // A missing repo scope is a refusal that repeats until the player signs in again, so
      // it is reported once rather than on every event — and named, because "403" tells a
      // player nothing they can act on. The receipt stays queued either way.
      const said = message(err)
      showNotice(
        /scope|403|forbidden/i.test(said)
          ? 'Could not publish your result: sign out and sign in again to allow result records.'
          : `Could not publish your result: ${said}`,
      )
      return
    }
  }
}

async function publishResult(): Promise<void> {
  if (!agent || !me || !snapshot) return
  const receipt = receiptFor(snapshot)
  if (!receipt) return
  enqueueReceipt(me, receipt)
  if (attempted.has(receipt.match)) return
  attempted.add(receipt.match)
  await flushOutbox()
}

/// The public queries. Nothing here is private: your receipts, anyone's rating and the
/// leaderboard are all folds over records on the network, so they need no session.
async function xrpc<T>(nsid: string, params: Record<string, string>): Promise<T> {
  const q = new URLSearchParams(params).toString()
  const res = await fetch(`${api}/xrpc/${nsid}?${q}`)
  const body = (await res.json().catch(() => ({}))) as { message?: string }
  if (!res.ok) throw new Error(body.message ?? `HTTP ${res.status}`)
  return body as T
}

let community: { profile: Profile; history: HistoryEntry[]; board: LeaderRow[] } | null = null
let communityError: string | null = null
let communityLoading = false

async function refreshCommunity(): Promise<void> {
  if (!me || communityLoading) return
  communityLoading = true
  renderCommunity()
  try {
    const actor = me
    const [profile, history, board] = await Promise.all([
      xrpc<Profile>('net.radiantware.uttt.getProfile', { actor }),
      xrpc<{ results: HistoryEntry[] }>('net.radiantware.uttt.getResults', { actor, limit: '10' }),
      xrpc<{ players: LeaderRow[] }>('net.radiantware.uttt.getLeaderboard', { limit: '10' }),
    ])
    community = { profile, history: history.results, board: board.players }
    communityError = null
  } catch (err) {
    // The game does not depend on any of this; a stale panel beats a broken page.
    communityError = message(err)
  } finally {
    communityLoading = false
    // A full render, not just this panel: it is also what asks for the names of the accounts
    // that just appeared.
    render()
  }
}

/// did:plc:jsnc76lyzlz7n6xi5ycywqe7 -> did:plc:jsnc76…wqe7
function shortDid(did: string): string {
  const parts = did.split(':')
  const id = parts[parts.length - 1] ?? did
  if (id.length <= 12) return did
  return `${parts.slice(0, -1).join(':')}:${id.slice(0, 6)}…${id.slice(-4)}`
}

function outcomeFromYourSide(entry: HistoryEntry): string {
  if (entry.outcome === 'draw') return 'draw'
  if (entry.outcome === 'abandoned') return 'abandoned'
  const won = entry.outcome === (entry.role === 'X' ? 'xWins' : 'oWins')
  return won ? 'won' : 'lost'
}

function row(...cells: (Node | string)[]): HTMLLIElement {
  const li = document.createElement('li')
  for (const c of cells) li.append(typeof c === 'string' ? document.createTextNode(c) : c)
  return li
}

function span(className: string, text: string): HTMLSpanElement {
  const s = document.createElement('span')
  s.className = className
  s.textContent = text
  return s
}

function renderCommunity(): void {
  const signedIn = Boolean(me)
  for (const id of ['standing', 'history', 'leaderboard']) el(id).hidden = !signedIn
  if (!signedIn) return

  const rating = el('rating')
  const record = el('record')
  if (community) {
    rating.textContent = String(community.profile.rating)
    const p = community.profile
    const bits = [`${p.wins}W ${p.draws}D ${p.losses}L`]
    if (p.unconfirmed) bits.push(`${p.unconfirmed} unconfirmed`)
    if (p.flagged) bits.push(`${p.flagged} flagged`)
    record.textContent = p.games === 0 ? '· no rated matches yet' : `· ${bits.join(' · ')}`
  } else {
    rating.textContent = communityLoading ? '…' : '–'
    record.textContent = communityError ? `· ${communityError}` : ''
  }

  const history = el<HTMLOListElement>('history-rows')
  history.textContent = ''
  const emptyHistory = el('history-empty')
  const entries = community?.history ?? []
  emptyHistory.hidden = entries.length > 0 || !community
  emptyHistory.textContent = community ? 'No finished matches yet — the first one lands here when it ends.' : ''
  for (const e of entries) {
    const who = span('who', nameFor(e.opponent))
    const moves = document.createElement('small')
    moves.textContent = ` · ${e.moves} ${e.moves === 1 ? 'move' : 'moves'}`
    who.append(moves)
    const li = row(
      who,
      span(`rating ${outcomeFromYourSide(e)}`, outcomeFromYourSide(e)),
      span(`badge ${e.status}`, e.status),
    )
    const when = new Date(e.endedAt).toLocaleString()
    li.title = `${e.moves} moves · you were ${e.role} · ${e.status} · ${when}`
    history.append(li)
  }

  const board = el<HTMLOListElement>('leaderboard-rows')
  board.textContent = ''
  const emptyBoard = el('leaderboard-empty')
  const players = community?.board ?? []
  emptyBoard.hidden = players.length > 0 || !community
  emptyBoard.textContent = community ? 'Nobody has finished a match yet.' : ''
  players.forEach((p, i) => {
    const li = row(
      span('rank', String(i + 1)),
      span('who', p.actor === me ? `${nameFor(p.actor)} (you)` : nameFor(p.actor)),
      span('what', `${p.games} ${p.games === 1 ? 'match' : 'matches'}`),
      span('rating', String(p.rating)),
    )
    if (p.actor === me) li.classList.add('you')
    board.append(li)
  })
}

/// Display name, then handle, then the DID itself. Every one of these is displayable, which is
/// why a failure anywhere in the chain is not an error — it is a shorter name.
function nameFor(did: string): string {
  const p = names.get(did)
  if (p?.displayName) return p.displayName
  if (p?.handle) return p.handle
  return shortDid(did)
}

/// Ask for names we do not have yet, in one request. The server caps the batch at ten.
async function hydrateNames(dids: string[]): Promise<void> {
  const want: string[] = []
  for (const did of dids) {
    if (!did || names.has(did) || askedForName.has(did) || want.includes(did)) continue
    want.push(did)
  }
  if (want.length === 0) return
  for (const did of want) askedForName.add(did)
  try {
    const q = want.slice(0, 10).map((d) => `actors=${encodeURIComponent(d)}`).join('&')
    const res = await fetch(`/api/profiles?${q}`)
    if (!res.ok) return
    const body = (await res.json()) as { profiles?: ProfileName[] }
    let learnt = false
    for (const p of body.profiles ?? []) {
      if (!p?.did) continue
      names.set(p.did, p)
      if (p.handle || p.displayName) learnt = true
    }
    if (learnt) render()
  } catch {
    // A missing name is a DID on screen; that is a shorter name, not a failure to report.
  }
}

function render(): void {
  const who = el('who')
  who.textContent = ''
  if (me) {
    who.append(document.createTextNode(`signed in as ${nameFor(me)} · `))
    const out = document.createElement('button')
    out.type = 'button'
    out.className = 'linkish'
    out.textContent = 'sign out'
    out.addEventListener('click', () => void signOut())
    who.append(out)
  }
  // One screen or the other: the login page has nothing of the game on it.
  el('login-view').hidden = Boolean(me)
  el('game-view').hidden = !me
  renderNotice()
  el('lobby').hidden = !me || Boolean(snapshot)
  const resume = el('resume')
  resume.hidden = !me || Boolean(snapshot) || !resumable || (me !== resumable.x && me !== resumable.o)
  if (!resume.hidden) {
    resume.textContent = `Resume the game you were in (${resumable?.role === 'X' ? 'as X' : 'as O'})`
  }
  el('table').hidden = !snapshot
  renderTableActions()
  renderInvitations()
  el('start').hidden = !me || Boolean(snapshot)
  if (snapshot) renderBoard()
  renderCommunity()
  // Names for whoever is on screen: this player, the opponents in their history, the
  // leaderboard. One batch, cached by the server for ten minutes.
  void hydrateNames([
    ...(me ? [me] : []),
    ...(community?.history.map((e) => e.opponent) ?? []),
    ...(community?.board.map((p) => p.actor) ?? []),
  ])
}

/// What a finished match offers: another one against the same player, and a way out.
function renderTableActions(): void {
  const bar = el('table-actions')
  const snap = snapshot
  bar.hidden = !snap || !me
  if (!snap) return

  const over = snap.result !== 'ongoing'
  // While the match is on, the only action is giving it up. Afterwards it is the offer of
  // another one, and the way out of the table.
  el('resign').hidden = over
  el('rematch').hidden = true
  el('rematch-accept').hidden = true
  el('rematch-decline').hidden = true
  el('rematch-note').hidden = true
  el('leave-table').hidden = !over
  if (!over) return

  const opponent = opponentOf()
  // An invitation from the other player *is* the rematch offer: they asked first.
  const offer = opponent ? invitations.find((i) => i.from === opponent) : undefined
  const waitingOn = opponent && sentChallenge && sentChallenge.to === opponent ? sentChallenge : null

  const note = el('rematch-note')
  note.hidden = !offer && !waitingOn
  if (offer && opponent) {
    note.textContent = `${nameFor(opponent)} wants a rematch.`
  } else if (waitingOn && opponent) {
    note.textContent = `Rematch offered — waiting for ${nameFor(opponent)} to accept…`
  }

  el('rematch').hidden = Boolean(offer) || Boolean(waitingOn)
  el('rematch-accept').hidden = !offer
  el('rematch-decline').hidden = !offer
  if (offer) {
    el('rematch-accept').onclick = () => void answerChallenge(offer.id, true)
    el('rematch-decline').onclick = () => void answerChallenge(offer.id, false)
  }
  el('leave-table').hidden = false
}

/// The lobby's two kinds of pending business: invitations someone sent this player, and the
/// one this player is waiting on.
function renderInvitations(): void {
  const list = el<HTMLUListElement>('invitations')
  list.textContent = ''
  const show = Boolean(me) && !snapshot && invitations.length > 0
  list.hidden = !show
  if (show) {
    for (const invitation of invitations) {
      const li = document.createElement('li')
      const who = document.createElement('span')
      who.className = 'who'
      who.textContent = nameFor(invitation.from)
      who.title = invitation.from
      const said = document.createElement('span')
      said.textContent = 'challenged you'
      const spacer = document.createElement('span')
      spacer.className = 'spacer'
      const play = document.createElement('button')
      play.type = 'button'
      play.textContent = 'Play'
      play.addEventListener('click', () => void answerChallenge(invitation.id, true))
      const decline = document.createElement('button')
      decline.type = 'button'
      decline.textContent = 'Decline'
      decline.addEventListener('click', () => void answerChallenge(invitation.id, false))
      li.append(who, said, spacer, play, decline)
      list.append(li)
    }
  }

  const waiting = el('sent-challenge')
  const pending = Boolean(me) && !snapshot && sentChallenge
  waiting.hidden = !pending
  if (pending && sentChallenge) {
    const first = waiting.firstChild
    if (first && first.nodeType === Node.TEXT_NODE) {
      first.textContent = `Waiting for ${nameFor(sentChallenge.to)} to accept… `
    }
  }
}

function renderBoard(): void {
  if (!snapshot) return
  if (snapshot.result !== 'ongoing') clearResume()
  const status = el('status')
  status.textContent = ''
  if (notice) {
    const line = document.createElement('div')
    line.className = 'notice'
    line.textContent = notice
    status.append(line)
  }
  const line = document.createElement('span')
  const opponentOffline = snapshot.result === 'ongoing' &&
    !(snapshot.you === 'X' ? snapshot.o_online : snapshot.x_online)
  if (snapshot.result !== 'ongoing') {
    const said = describe(snapshot.result)
    line.textContent =
      matched && published.has(matched.match_id) ? `${said} · result published` : said
  } else if (opponentOffline) {
    line.innerHTML = '<strong>your opponent has left</strong>'
  } else if (snapshot.turn === snapshot.you) {
    line.innerHTML = '<strong>your move</strong>'
  } else {
    line.textContent = 'waiting for the other player'
  }
  if (snapshot.result === 'ongoing' && !opponentOffline) {
    const forced = snapshot.next_board
    const mineTurn = snapshot.turn === snapshot.you
    line.append(document.createTextNode(
      forced === null || forced === undefined
        ? (mineTurn ? ' · play anywhere' : ' · they may play anywhere')
        : (mineTurn ? ` · play in board ${forced + 1}` : ` · they play in board ${forced + 1}`),
    ))
  }
  line.append(document.createTextNode(` · ${snapshot.moves} moves · you are ${snapshot.you}`))
  status.append(line)

  const board = el('board')
  board.textContent = ''
  const mine = snapshot.turn === snapshot.you && snapshot.result === 'ongoing'
  const forced = snapshot.next_board ?? null
  for (let b = 0; b < 9; b++) {
    const sub = document.createElement('div')
    sub.className = 'sub'
    const winner = snapshot.won[b]
    const open = !winner || winner === '.'
    if (winner && winner !== '.') {
      sub.classList.add('won')
      sub.dataset.winner = winner
    }
    // The board the server says you must play in is lit; the others are visibly out of play.
    const playableBoard = mine && open && (forced === null || forced === b)
    if (playableBoard) sub.classList.add('active')
    else if (mine && open) sub.classList.add('dimmed')
    for (let c = 0; c < 9; c++) {
      const cell = document.createElement('button')
      cell.type = 'button'
      cell.className = 'cell'
      const mark = snapshot.cells[b * 9 + c]
      if (mark === 'X' || mark === 'O') {
        cell.classList.add(mark)
        cell.textContent = mark
      } else if (pendingCell && pendingCell.board === b && pendingCell.cell === c) {
        cell.classList.add(pendingCell.mark, 'pending')
        cell.textContent = pendingCell.mark
      }
      if (playableBoard && mark === '.') {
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

/// The notice area exists twice — once per view — because only one view is ever on screen and
/// the sign-in page needs to report its own failures where the player is looking.
function renderNotice(): void {
  const text = notice ?? ''
  for (const id of ['notice', 'login-notice']) {
    const box = document.getElementById(id)
    if (!box) continue
    box.hidden = !text
    box.textContent = text
  }
}

function showNotice(text: string): void {
  notice = text
  renderNotice()
  renderBoard()
  window.setTimeout(() => {
    notice = null
    renderNotice()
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
  // Before this was split into two views the failure notice lived in the page's main flow and
  // stayed visible. Now it has to be put where the player is looking: the login page, which is
  // the only thing they can see when boot fails.
  notice = `Could not start: ${message(err)}`
  const login = document.getElementById('login-view')
  if (login) login.hidden = false
  renderNotice()
  console.error(err)
})

console.info('uttt client (rivet) loaded')
