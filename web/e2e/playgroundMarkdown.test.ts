/**
 * The Playground's markdown rendering.
 *
 * A model answers in markdown, and the dashboard renders it as markdown. The
 * raw text stays one click away, because the rendered form is a view of the
 * text, not the text itself.
 *
 * The reply comes from a language model through an upstream provider, so it
 * is untrusted input on the dashboard's own origin, where the session cookie
 * lives. Two properties are asserted here:
 *
 *   1. The markdown is rendered: bold is a bold element, a list is a list,
 *      a link is a link.
 *   2. Raw HTML in the reply is shown as text, never run.
 *
 * A fake upstream answers with a canned markdown reply, because the
 * assertion is about the dashboard's rendering, not about a provider.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20503
const UPSTREAM_PORT = 20504
const SLOW = 60_000
const SHOTS = join(resolve(import.meta.dirname, '..', '..'), 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'

const PROVIDER = 'deepseek'
const MODEL = 'deepseek-chat'
const WIRE_MODEL = `${PROVIDER}/${MODEL}`

/**
 * The canned markdown reply: bold, a list, a link, and raw HTML that must
 * be shown as text rather than run.
 */
const MARKDOWN_REPLY = [
  '**Al-Khwarizmi** is the father of algebra.',
  '',
  '- His book introduced the method.',
  '- The word "algorithm" comes from his name, *Latinized* by Europe.',
  '',
  'See [the manual](https://example.com/manual).',
  '',
  '<img src=x onerror="window.__playgroundXss = true">',
].join('\n')

/** The same reply as an SSE stream, in three deltas. */
function markdownStream(): string {
  const chunk = (content: string) =>
    'data: ' +
    JSON.stringify({
      object: 'chat.completion.chunk',
      model: MODEL,
      choices: [{ index: 0, delta: { content }, finish_reason: null }],
    }) +
    '\n\n'
  const body =
    chunk(MARKDOWN_REPLY.slice(0, 20)) +
    chunk(MARKDOWN_REPLY.slice(20, 60)) +
    chunk(MARKDOWN_REPLY.slice(60))
  const done =
    'data: ' +
    JSON.stringify({
      object: 'chat.completion.chunk',
      model: MODEL,
      choices: [{ index: 0, delta: {}, finish_reason: 'stop' }],
    }) +
    '\n\n'
  return body + done
}

let app: Dashboard
let page: Page
let stopUpstream: (() => void) | undefined

beforeAll(async () => {
  const server = Bun.serve({
    port: UPSTREAM_PORT,
    async fetch(req) {
      const url = new URL(req.url)
      if (url.pathname.endsWith('/chat/completions')) {
        return new Response(markdownStream(), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        })
      }
      return new Response('not found', { status: 404 })
    },
  })
  stopUpstream = () => {
    void server.stop(true)
  }

  app = await startDashboard(PORT)
  page = app.page

  // Every entry visible, so the Playground link renders.
  await page.request.put(`${app.baseURL}/api/settings`, {
    data: { navVisibility: { hidden: [], order: [] } },
  })

  const conn = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: PROVIDER,
      name: 'playground-markdown-e2e',
      apiKey: 'sk-upstream',
      authType: 'apiKey',
      isActive: 1,
      data: {
        apiKey: 'sk-upstream',
        baseUrl: `http://127.0.0.1:${UPSTREAM_PORT}/chat/completions`,
      },
    },
  })
  if (!conn.ok()) {
    throw new Error(`seed connection failed: ${conn.status()} ${await conn.text()}`)
  }
}, 120_000)

afterAll(async () => {
  await app?.stop()
  stopUpstream?.()
})

describe('playground markdown', () => {
  test(
    'renders a markdown reply and keeps the raw text one click away',
    async () => {
      await page.goto(`${app.baseURL}/dashboard/playground`, {
        waitUntil: 'domcontentloaded',
        timeout: SLOW,
      })

      await page.getByLabel('Model to chat with').waitFor({ timeout: SLOW })
      await page.getByLabel('Model to chat with').fill(WIRE_MODEL)
      await page.getByLabel('Prompt to send').fill('Who was Al-Khwarizmi?')

      await page.getByRole('button', { name: 'Send' }).click()

      const log = page.getByRole('log', { name: 'Conversation' })
      await log.waitFor({ timeout: SLOW })
      await log.getByText('Al-Khwarizmi', { exact: false }).first().waitFor({ timeout: SLOW })

      // The markdown is rendered, not shown as source: the bold run is a bold
      // element and the bullets are list items.
      await log.locator('strong', { hasText: 'Al-Khwarizmi' }).waitFor({ timeout: SLOW })
      await log.locator('em', { hasText: 'Latinized' }).waitFor({ timeout: SLOW })
      const items = await log.locator('li').count()
      expect(items).toBe(2)
      const link = log.locator('a[href="https://example.com/manual"]')
      expect(await link.count()).toBe(1)
      expect(await link.innerText()).toBe('the manual')

      // The raw HTML in the reply is shown as text, never as an element.
      expect(await log.locator('img').count()).toBe(0)
      const xss = await page.evaluate(() => (window as any).__playgroundXss)
      expect(xss).toBeUndefined()

      // The raw view shows the source, so the operator can copy exactly what
      // the model wrote.
      await page.getByRole('button', { name: 'Raw' }).click()
      await log.getByText('**Al-Khwarizmi**', { exact: false }).first().waitFor({ timeout: SLOW })
      expect(await log.locator('strong').count()).toBe(0)

      // And back to the rendered form.
      await page.getByRole('button', { name: 'Markdown' }).click()
      await log.locator('strong', { hasText: 'Al-Khwarizmi' }).waitFor({ timeout: SLOW })

      if (CAPTURE) {
        mkdirSync(SHOTS, { recursive: true })
        // The reply itself, not the page around it: the thing that changed is
        // the rendered markdown, and a screenshot of the whole page would not
        // show it at a readable size.
        await log.screenshot({ path: join(SHOTS, 'playground-markdown.png') })
      }
    },
    SLOW,
  )
})
