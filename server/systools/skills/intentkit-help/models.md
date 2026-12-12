---
description: Choosing an agent's AI model and reasoning effort — which kinds of models are offered, how to pick by role, how model versions update, and how reasoning levels adapt to each model. Load when a user asks which model to use, what a model rating means, or what reasoning effort does.
---

## What's offered

The model list depends on which AI providers this deployment has configured, so it can differ between installations but stays fixed while the service is running. Models come from providers such as Google (Gemini), OpenAI (GPT), Anthropic (Claude), xAI (Grok), DeepSeek, Qwen, MiniMax, Xiaomi MiMo, Moonshot Kimi, and Z.ai GLM — some directly, some through OpenRouter.

In the agent form's **AI Model** picker, each model shows:

- **Provider**
- **Price level**, **Intelligence**, and **Speed** — 1–5 ratings for comparing models (higher intelligence/speed is better; higher price level is more expensive).
- **Input badges** — whether it accepts images, audio, video, or files.

If no model is chosen, the agent uses the deployment's default model.

## Picking by role

Match the model to the agent's job. The lead's agent-manager uses these roles (the actual pick depends on what's configured here; examples are current ones):

- **Default workhorse** — balanced cost and quality for most agents (e.g. Gemini Flash, MiniMax).
- **Lite** — cheap and fast, for simple or high-volume jobs (e.g. Gemini Flash Lite, GLM Flash, DeepSeek Flash).
- **Smartest** — complex reasoning, hard analysis, planning (e.g. Claude Opus, Gemini Pro, GPT Sol).
- **Fastest** — lowest latency for snappy interactions (e.g. Gemini Flash Lite, Qwen Flash).
- **Multimodal** — understanding images, audio, or video (e.g. Gemini Flash).
- **Writing** — high-quality English writing (e.g. Claude Sonnet).
- **Chinese writing** — Chinese-native models first (e.g. Qwen Max).
- **Finance / analysis** — quantitative and financial work (e.g. Claude Opus, DeepSeek Pro).
- **Search / real-time** — models with strong built-in web search (e.g. Grok, which also searches X; Gemini Flash).
- **Broadest knowledge** — wide world knowledge (e.g. Claude Opus).

Easiest path: tell the lead what the agent does, or name a model ("use Claude for this one"); it maps the request to the closest available model.

Tips:

- Start with the default or a lite model; move up only if quality isn't good enough. Smarter models cost more and are often slower.
- For agents that must read images or other media users send, choose a model with the matching input badge.
- The team lead's own model is chosen by the system and can't be changed.

## Model versions update automatically

Agents store a model *family* (like "Gemini Flash" or "Claude Sonnet"), not a fixed version. When the platform moves a family to a newer version, agents using it switch automatically — no reconfiguration needed. If a model is retired, agents that used it are routed to its successor. The new model's behavior applies; old-model quirks aren't preserved.

## Reasoning effort

**Reasoning Effort** controls how much the model thinks before answering. Levels, weakest to strongest:

`none` → `minimal` → `low` → `medium` → `high` → `xhigh` → `max`

- **Leave it unset** ("Model default") to use each model's recommended level. This is the right choice for most agents.
- **Higher effort** helps on hard, multi-step problems but costs more and responds slower.
- **Lower effort or none** suits simple, fast replies.

### How it adapts per model

Models support different subsets of levels. The platform automatically adjusts your choice:

- If the model supports the level you picked, it's used as-is.
- Otherwise it moves to the nearest supported level (ties round up).
- Some models can't turn reasoning off; choosing `none` for them gives their lowest supported level.
- Some models support only one or two levels (for example just "off" and "high"), so finer choices collapse to those.

You can set the level in the agent form (**LLM → Reasoning Effort**) or ask the lead ("set the analyst's reasoning effort to high"). Changing the model later keeps your chosen level and re-adapts it to the new model.

## Quick answers

- **"Which model is best?"** Depends on the job; for most agents the default is fine. For difficult reasoning pick a "smartest" model; for cheap bulk work pick a lite one.
- **"Why doesn't my agent see the image I sent?"** Its model may not accept image input — check the badges and switch to a multimodal model.
- **"I set max but it seems the same."** The model may not support `max`; it was adjusted to the nearest level it does support.
