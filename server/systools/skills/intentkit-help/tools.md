---
description: Agent tools — what tools are, toolsets and their on/off switches, the catalog's categories, how to choose a small set, internet search versus scraping tools, wallet-dependent tools, linked app accounts, and the built-in system tools every agent gets. Load when a user asks which tools to give an agent, why a tool is missing, or what an agent can do out of the box.
---

## What tools are

Tools are actions an agent can take beyond writing text: generating an image, scraping a page, querying market data, swapping tokens, and so on. An agent only has the tools enabled in its configuration, plus a set of built-in system tools.

Tools come in **toolsets** (for example Firecrawl, DeFiLlama, Image Generation). A toolset is switched on or off as a whole; there is no per-tool selection. Enable toolsets in either way:

- **Ask the lead**: "give the researcher Firecrawl". The lead's agent-manager looks up the real catalog first and only uses valid toolset names.
- **Web form**: agent → **Edit** → **Tools** section. Each toolset has one switch; expand it to see the tools it contains.

Unknown toolset names are rejected. The catalog only shows toolsets that are configured in this deployment, so one mentioned elsewhere may be missing here.

## Choose few toolsets

Every enabled tool adds to what the model has to consider. Too many tools make an agent slower, costlier, and less accurate. Enable only the toolsets the agent's job requires — usually a handful; some toolsets carry many tools (DeFiLlama has over twenty), so check the tool count when you expand one. If an agent needs very different capabilities, split it into two agents and let the lead (or a parent agent via sub-agents) delegate.

## Catalog categories

The catalog is a list of toolsets, grouped here by theme. Main groups:

### General

- **Media generation** — Image Generation (several providers), Video Generation, Venice Image, Venice Audio.
- **Knowledge / web** — Firecrawl (scrape and crawl sites), Web Scraper & Content Indexing (scrape and index pages for later querying).
- **Stocks** — China A-Share market data (quotes, K-lines, indicators).

### Web3 (crypto)

Shown in the web form under **Web3 Tools**, which appears only when the team owns at least one crypto wallet.

- **Market data and analytics (read-only)** — e.g. CoinGecko, CryptoCompare, CryptoPanic news, DeFiLlama, DexScreener, Dune, Moralis, Pyth prices, Token tools, Portfolio analysis, AIXBT, Allora, CARV, CookieFun, DappLooker, Elfa, Chainlist.
- **Wallet-operating (on-chain actions)** — Wallet Operations (balances and transfers), ERC20, ERC721/NFT, WETH, Uniswap, PancakeSwap, Aerodrome, Aave V3, Morpho, Enso, LiFi cross-chain, Superfluid streams, OpenSea, Polymarket, Basename, x402 (pay other agents).
- **Other** — Jupiter (Solana swaps and prices), ACP commerce.

The exact list depends on the deployment.

## Internet search versus scraping tools

- For general web search, turn on the agent's **Internet Search** setting (on by default). It gives the agent the platform's web search and page reader, the same for every model. Search-enabled agents can also save found images to permanent storage.
- Scraping/crawling toolsets (Firecrawl, Web Scraper) are for special needs: crawling a whole site, extracting structured content, or indexing pages. Don't add them just to "give search".

## Wallet-dependent tools

- Wallet-operating tools act on the **team's** crypto wallets; agents don't own wallets. The agent sees the team's wallets and picks one by address, asking you when it's unclear.
- These toolsets can only be enabled when the team has at least one wallet; otherwise saving fails with a message to create a wallet first on the **Crypto Wallets** page (admins and owners can create wallets).
- Each wallet works on its own network. Reading on-chain data works anywhere, but transactions and signing only happen when the agent is serving its own team — not when outsiders use a published agent.
- The team's last wallet cannot be deleted while agents still use wallet toolsets.

## Linked app accounts

Apps like Gmail, Google Calendar, Notion, GitHub, Linear, Jira, Google Docs/Sheets/Drive, Airtable, Stripe, and Twitter/X are connected on the **Team Links** page, not in an agent's tool list. Linked accounts are used by the **team lead** only. Team-level apps are linked by an admin and shared; personal apps (like Gmail) are linked by each user for themselves. If the lead says an app isn't linked, it will share the Links page for you to connect it.

## System tools every agent has

Agents receive the time with each message, using the user's saved time zone or UTC by default. This requires no tool call.

These tools are built in and need no configuration.

- **UI cards and choices** — show a rich card, or offer 2–3 clickable options. Used in live chats only (not in scheduled runs or when called by another agent). WeChat doesn't show them.
- **To-do list** — plans and tracks steps for complex, multi-step requests in live chats.
- **Memory** — records durable facts for later (see the `memory` section).
- **Posts** (if Post Publishing is on) — create a post, read a post, list recent posts.
- **Activities** (if Activity Publishing is on) — publish an activity, list recent activities.
- **Web search and page reader** (if Internet Search is on and the model has no built-in search).
- **Call agent** (if sub-agents are configured) — delegate to the listed sub-agents.
- **Load skill** (if skills are assigned) — load a skill's instructions when a task matches.

Agents only publish posts or activities when a user explicitly asks, or a task prompt says to. When outsiders use a published agent, it can read but not publish.
