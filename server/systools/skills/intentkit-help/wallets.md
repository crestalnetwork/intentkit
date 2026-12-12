---
description: Team crypto wallets — wallet providers (Coinbase CDP, native, Safe, Privy, read-only), supported networks and default network, creating, renaming and deleting wallets, Safe spending limits, which agents and tools use wallets, and the safety rule that only the team itself can operate them. Load when a user asks about wallets, on-chain actions, web3 tools or funds.
---

## What team wallets are

Crypto wallets belong to the **team**, never to an individual agent. A team can own several wallets. Any agent of the team that has wallet tools can use any of the team's wallets. The agent sees the list of team wallets (name, address, provider, network) and picks one by address for each action. It asks the user when the choice is unclear.

The lead itself has no wallet tools and cannot create or manage wallets. All wallet management happens on the web page.

## Where to manage wallets

Open the account menu (top right) → **Crypto Wallets**.

- Every member can see the team's wallets and copy their addresses.
- Only team **admins and owners** can create, rename, change the network of, or delete a wallet.

## Wallet providers

When creating a wallet you choose a provider:

- **Coinbase Server Wallet (CDP):** held by Coinbase Developer Platform. Available only if the platform operator has set it up.
- **Native Wallet:** a key generated and stored by the platform.
- **Safe Wallet:** a Safe smart account with an optional weekly USDC spending limit.
- **Privy Wallet:** a Privy server wallet.
- **Readonly Wallet:** watches an existing address you enter. It can be used for reading balances and on-chain data but **cannot sign or send anything**.

Privy and Safe wallets can only be created if the creator or the team owner signed in with a Privy account. Otherwise creation fails with an error; choose another provider.

## Networks

Each wallet has one default network, which its tools use. Choices:

- base-mainnet (the default if you don't pick one)
- ethereum-mainnet
- polygon-mainnet
- arbitrum-mainnet
- optimism-mainnet
- bnb-mainnet
- base-sepolia (testnet)

You can change the network of CDP, native and readonly wallets later from the network selector on the wallet card. **Safe and Privy wallets are set up on one chain and their network can't be changed after creation.** Create a new wallet for another chain.

## How do I create a wallet?

1. Crypto Wallets → **New Wallet**.
2. Enter a **Name**. It is required, up to 50 characters, and must be unique within the team.
3. Pick a **Provider** and a **Default Network**.
4. For a readonly wallet, enter the **Address to watch**.
5. For a Safe wallet, optionally set a **Weekly spending limit (USDC)**.
6. Create. The new wallet's address appears on its card.

To fund a wallet, send assets to its address on its network from any external wallet or exchange.

## Renaming, changing network, deleting

- **Rename:** edit the name on the wallet card. The new name must also be unique in the team.
- **Change network:** use the network selector on the card. Not possible for Safe or Privy wallets.
- **Delete:** click Delete and confirm. **Funds are not moved automatically.** Empty the wallet first, because deletion cannot be undone. You also can't delete the team's **last** wallet while any active team agent has wallet tools turned on. Remove those tools from the agents first, or create another wallet.

## Spending limits

- A Safe wallet can have a weekly USDC spending limit, set when it is created. It is enforced on-chain by the Safe account and shown on the wallet card as "Weekly limit: N USDC". The web page can't change it afterwards.
- Other providers (CDP, native, Privy) have no built-in spending limit. An agent with wallet tools can move whatever the wallet holds, so only fund them with amounts you're comfortable letting agents manage.

## Which tools use wallets

Tools are grouped in the agent's tool picker. The **Web3 Tools** group appears only when the team owns at least one wallet. It contains two kinds of tools:

- **Wallet-operating tools** act through a team wallet. Examples: Wallet Operations (CDP), ERC20, ERC721, WETH, Uniswap, Aerodrome, PancakeSwap, Aave V3, Morpho, Enso Finance, Superfluid, OpenSea, Basename, Polymarket, x402, LiFi Token Transfer. An agent can have these turned on only if the team owns at least one wallet. Otherwise you get an error asking you to create a wallet first on Crypto Wallets.
- **Read-only web3 tools** (market data, on-chain analytics, crypto news and similar) need no wallet.

To let an agent act on-chain: create a wallet, then turn on the relevant wallet tools for that agent. The lead's agent-manager can do this, or you can use the agent's settings page.

## Safety rule: only the team can operate its wallets

Signing and sending transactions are allowed only when the agent is working for its own team: a team member chatting with it, or one of the team's scheduled tasks. If an agent is published and used by people outside the team (guests), they can still use read-only tools, but the agent **cannot** sign or send anything from the team's wallets in that conversation. Tools that publish posts or activities are also hidden from guests.

Readonly wallets can never sign, even for the team.
