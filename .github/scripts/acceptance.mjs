import assert from 'node:assert/strict'
import { once } from 'node:events'
import { createServer } from 'node:http'

const gateway = process.env.STACK === 'crestalnetwork/intentkit'
const origin = gateway ? 'https://gateway.test' : 'http://api:8000'
const api = gateway ? '/api' : ''
const auth = Buffer.from(process.env.BASIC_AUTH_USER + ':' + process.env.BASIC_AUTH_PASSWORD).toString('base64')
const reply = 'Hello 迁移验证 🌱'
const marker = 'acceptance-记忆'
const summary = 'Stored fixture finding'
let writes = 0
let summaries = 0
let recalled = false

// Check the model wire format separately from the public chat history.
function checkMessageTime(input) {
  assert.ok(!input.tools?.some(t => t.function?.name === 'current_time'))
  const users = input.messages.filter(m => m.role === 'user')
  assert.equal(users.length, 1)
  const content = users[0].content
  const text = typeof content === 'string' ? content : content.map(part => part.text).join('')
  const stamp = text.match(/\n\n<current_time timezone="UTC" weekday="(\w+)" unix="(\d+)">([^<]+)<\/current_time>$/)
  assert.ok(stamp, 'missing time on the user message')
  assert.equal(text.split('<current_time ').length, 2)
  const time = new Date(stamp[3])
  assert.equal(time.getTime(), Number(stamp[2]) * 1000)
  assert.equal(time.toLocaleString('en-US', { weekday: 'long', timeZone: 'UTC' }), stamp[1])
  assert.ok(Math.abs(time.getTime() - Date.now()) < 60000, 'stale message timestamp')
}

// No external model or network. Split frames inside multi-byte characters.
const fixture = createServer(async (req, res) => {
  assert.equal(req.url, '/v1/chat/completions')
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  const input = JSON.parse(Buffer.concat(chunks))
  const common = { id: 'test', model: input.model, created: Math.floor(Date.now() / 1000) }
  const usage = { prompt_tokens: 104, completion_tokens: 16, total_tokens: 120 }
  const history = JSON.stringify(input.messages)
  if (!input.stream) {
    const synthesis = history.includes('ENTRIES (newest first)')
    if (synthesis) {
      assert.ok(history.includes(marker))
      summaries++
    }
    const content = synthesis ? JSON.stringify({ constraints: [], summary, open_questions: [] }) : reply
    res.writeHead(200, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ ...common, object: 'chat.completion', usage,
      choices: [{ index: 0, message: { role: 'assistant', content }, finish_reason: 'stop' }] }))
    return
  }
  checkMessageTime(input)
  res.writeHead(200, { 'Content-Type': 'text/event-stream' })
  function send(delta, reason = null) {
    const event = { ...common, object: 'chat.completion.chunk',
      choices: [{ index: 0, delta, finish_reason: reason }], ...(reason && { usage }) }
    const frame = Buffer.from('data: ' + JSON.stringify(event) + '\n\n')
    for (let i = 0; i < frame.length; i += 7) res.write(frame.subarray(i, i + 7))
  }
  send({ role: 'assistant', content: '' })
  if (history.includes('write-finding') && writes === 0) {
    assert.ok(input.tools.some(t => t.function?.name === 'record_memory'))
    const args = { display_message: 'Remembering', scope: 'team', topic: 'subject_facts',
      claim: marker, user_stated: false, evidence: 'fixture evidence' }
    send({ tool_calls: [{ index: 0, id: 'call_record', type: 'function',
      function: { name: 'record_memory', arguments: JSON.stringify(args) } }] })
    writes++
    send({}, 'tool_calls')
  } else {
    if (history.includes('new-chat-check')) {
      assert.ok(history.includes(summary))
      assert.ok(!history.includes('fixture evidence'))
      recalled = true
    }
    send({ content: 'Hello 迁移' })
    send({ content: '验证 🌱' })
    send({}, 'stop')
  }
  res.end('data: [DONE]\n\n')
})

async function request(path, { status, body, anonymous = false } = {}) {
  const headers = {}
  if (gateway && !anonymous) headers.authorization = 'Basic ' + auth
  if (body && !(body instanceof FormData)) {
    headers['content-type'] = 'application/json'
    body = JSON.stringify(body)
  }
  const response = await fetch(origin + path, {
    method: body ? 'POST' : 'GET', headers, body, redirect: 'error', signal: AbortSignal.timeout(30000),
  })
  if (status) assert.equal(response.status, status, path)
  else assert.ok(response.ok, path + ' returned ' + response.status)
  return response
}

async function json(path, body) {
  return (await request(api + path, { body })).json()
}

async function checkGateway() {
  for (const path of ['/agents', '/api/ready', '/static/missing']) {
    await request(path, { anonymous: true, status: 401 })
  }
  const html = await (await request('/agents')).text()
  assert.match(html, /<html/)
  const assets = new Set(html.match(/\/_next\/static\/[\w~./-]+\.(?:js|css)/g))
  for (const ext of ['js', 'css']) {
    const path = [...assets].find(p => p.endsWith('.' + ext))
    assert.ok(path, 'missing ' + ext)
    const res = await request(path)
    assert.match(res.headers.get('content-type'), ext === 'js' ? /javascript/ : /css/)
    assert.ok((await res.text()).length > 100)
  }
  console.log('Caddy TLS, authentication, frontend and assets passed')
}

async function checkStorage() {
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64')
  const form = new FormData()
  form.set('file', new Blob([png], { type: 'image/png' }), 'check.png')
  const { path } = await json('/agents/upload-picture', form)
  assert.match(path, /^local\/avatars\/[a-z0-9]+\.png$/)
  const url = '/static/' + path
  if (gateway) await request(url, { anonymous: true, status: 401 })
  const stored = gateway ? await request(url) : await fetch('http://rustfs:9000' + url, { signal: AbortSignal.timeout(8000) })
  assert.equal(stored.status, 200)
  assert.deepEqual(Buffer.from(await stored.arrayBuffer()), png)
  console.log('Object upload and byte-for-byte read passed')
}

async function chat(agent, message) {
  const base = agent + '/chats'
  const { id } = await json(base, {})
  assert.ok(id)
  const path = base + '/' + id + '/messages'
  const res = await request(api + path, { body: { message, stream: true } })
  assert.match(res.headers.get('content-type'), /text\/event-stream/)
  const text = await res.text()
  assert.ok(text.includes(reply) && text.includes('[DONE]'), 'incomplete stream')
  const { data } = await json(path + '?limit=10')
  assert.ok(data.some(item => item.message === message), 'original user message changed')
  assert.ok(data.some(item => item.message === reply), 'missing chat history')
  return data.flatMap(item => item.tool_calls || [])
}

fixture.listen(9595, '0.0.0.0')
await once(fixture, 'listening')
try {
  if (gateway) await checkGateway()
  assert.equal((await json('/health')).status, 'healthy')
  assert.equal((await json('/ready')).status, 'ready')
  assert.ok((await json('/metadata/llms')).some(model => model.id === 'offline-chat'))
  await checkStorage()
  await json('/agents', { id: 'release-check', model: 'offline-chat', name: 'Release check' })
  const tools = await chat('/agents/release-check', 'write-finding')
  assert.ok(tools.some(t => t.name === 'record_memory' && t.success))
  await chat('/agents/release-check', 'new-chat-check')
  await chat('/lead', 'lead-check')
  assert.equal(writes, 1)
  assert.equal(summaries, 1)
  assert.ok(recalled, 'the second chat did not receive its memory')
  console.log('Message timestamps, original user text and removal of the time tool passed')
  console.log('Go API, streaming, tool, synthesis, new chat, lead and stored history passed')
} finally {
  fixture.close()
  fixture.closeAllConnections()
}
