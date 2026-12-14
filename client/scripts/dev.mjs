// A dev server for the page: the built client, a /config.js with a dev token, and /xrpc
// proxied to a real deployment. It exists so the signed-in panels can be looked at without
// an OAuth round trip per change.
//
//   node client/scripts/dev.mjs <did> [--port 8787] [--upstream https://uttt.wickd.xyz]
//                                  [--token <service JWT>]
//
// Without --token the page is a viewer: the token it injects is synthetic, only decoded for
// display, so the standing, history, leaderboard and typeahead work but no actor connection
// opens (the actor verifies signatures). Pass a real service JWT — `getServiceAuth` with the
// game's audience — to make it a player, which is what the lobby needs to test a challenge.
import { createServer } from 'node:http'
import { readFile } from 'node:fs/promises'
import { extname, join, normalize } from 'node:path'

const args = process.argv.slice(2)
const did = args.find((a) => !a.startsWith('--')) ?? 'did:plc:jsnc76lyzlz7n6xi5ycywqe7'
const flag = (name, fallback) => {
  const i = args.indexOf(`--${name}`)
  return i >= 0 ? args[i + 1] : fallback
}
const port = Number(flag('port', '8787'))
const upstream = flag('upstream', 'https://uttt.wickd.xyz').replace(/\/$/, '')
const dist = new URL('../dist/', import.meta.url).pathname

const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
// A real service token if one was passed; otherwise something the page can decode and the
// actor will refuse, which is honest for a viewer.
const realToken = flag('token', '')
const devToken =
  realToken ||
  [
    b64({ alg: 'ES256K', typ: 'JWT' }),
    b64({ iss: did, aud: 'did:web:uttt.wickd.xyz#uttt_game', lxm: 'net.radiantware.uttt.match', exp: 2e9 }),
    'dev',
  ].join('.')

const types = {
  '.html': 'text/html',
  '.js': 'application/javascript',
  '.css': 'text/css',
  '.svg': 'image/svg+xml',
  '.ttf': 'font/ttf',
  '.woff2': 'font/woff2',
}

async function proxy(res, path) {
  try {
    const r = await fetch(upstream + path, { method: 'GET' })
    res.writeHead(r.status, { 'Content-Type': r.headers.get('content-type') ?? 'application/json' })
    res.end(Buffer.from(await r.arrayBuffer()))
  } catch (err) {
    res.writeHead(502, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ error: 'UpstreamUnavailable', message: String(err) }))
  }
}

createServer(async (req, res) => {
  const url = new URL(req.url, `http://127.0.0.1:${port}`)
  if (url.pathname === '/config.js') {
    res.writeHead(200, { 'Content-Type': 'application/javascript' })
    res.end(`window.__UTTT__ = ${JSON.stringify({
      aud: 'did:web:uttt.wickd.xyz#uttt_game',
      lxm: 'net.radiantware.uttt.match',
      rivetUrl: 'https://rivet.wickd.xyz',
      devToken,
    })};\n`)
    return
  }
  if (url.pathname.startsWith('/xrpc/') || url.pathname.startsWith('/api/') ||
      url.pathname.startsWith('/oauth/') || url.pathname === '/client-metadata.json') {
    return proxy(res, url.pathname + url.search)
  }
  const name = url.pathname === '/' ? 'index.html' : normalize(url.pathname).replace(/^\/+/, '')
  const file = join(dist, name)
  if (!file.startsWith(dist)) {
    res.writeHead(403).end()
    return
  }
  try {
    const body = await readFile(file)
    res.writeHead(200, { 'Content-Type': types[extname(file)] ?? 'application/octet-stream' })
    res.end(body)
  } catch {
    res.writeHead(404, { 'Content-Type': 'text/plain' }).end('not found')
  }
}).listen(port, '127.0.0.1', () => {
  console.log(`dev server: http://127.0.0.1:${port}/  (as ${did}, queries from ${upstream})`)
})
