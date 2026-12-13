# Admin: Providers and Credentials

This page covers the account controls in Admin. Choosing which provider route suits you, and what each costs, is in [Accounts](accounts.md).

## Providers

**Admin > Providers** lists every provider account Gormlin knows about. The first row of controls is:

- A status indicator and word for the whole provider system (`active`, `held`, and similar). Hover it to see the configuration and runtime revision numbers.
- **Refresh** rereads the provider status and the account names.
- **Add account** opens the add-account form (below).
- **Add an OpenAI-compatible host** opens the form for hosts that speak the OpenAI chat format (below).

Each account is one row you can open. The collapsed row shows the account name, provider and route kind, where its credential comes from, the payer, how many routes it has, and the current readiness of each route, plus any cause if something is wrong. Open it to reach everything else.

### Add account

1. Press **Add account**.
2. Choose a **Provider** from the list: `Claude subscription`, `Claude API`, `OpenAI Codex`, `OpenAI API`, `Gemini API`, `Ollama Cloud` or `Ollama`.
3. A line under the list tells you what Gormlin found on this machine for that route. What you see next depends on the route:
   - **Install Claude Code** or **Install Codex** appears when the program is missing. It opens a consent panel showing the exact install command; **Run the install** runs it. Nothing runs until you press that button.
   - **Sign in** opens the program's own sign-in. Finish there, then **Check again**.
   - For an API-key route where a key was found in your environment, you can choose **The key found in your environment** or **A different key I paste**. A pasted key comes with where to get it, an **Open key page** link and what a real key looks like. The key goes straight to Gormlin's protected credential store and is not shown again.
   - **Endpoint (optional)** appears for local Ollama. Leave it empty to use the Ollama found on this machine, or enter another address on this computer, for example `http://127.0.0.1:11435`.
   - For Codex, **Resolved executable** and **Installation locator** show what Gormlin found; **Choose a different file** opens a file picker. Codex's path is never typed in.
4. Press **Connect**. While it works the button reads `Connecting...` and **Cancel** asks the host to stop (`Requesting cancellation...`).

On success the new account appears in the list and its models are read.

### Add an OpenAI-compatible host

Press **Add an OpenAI-compatible host** and fill in:

- **Host**: choose from the list of host presets. A **Try again** button appears if the preset list could not be read.
- **Display name**
- **Base URL**, for example `https://host.example/v1`
- **API key**
- **Price source**: `Use the host's published pricing page (shown under Published model pricing)` (only for a host whose published price page Gormlin reads, Fireworks), `Use the price the host publishes` (only for a host whose price list Gormlin reads, OpenRouter), `I type a price per million input and output tokens` (which shows **Input dollars per million tokens** and **Output dollars per million tokens**; type 0 for a host that is free), or `No price: runs on this computer` (only when the base URL is on this computer). A host that is not on this computer needs a price: if the base URL moves off this computer while No price is chosen, the form switches to a typed price and says "A host that is not on this computer needs a price. Enter one, or 0 if it is free."

**Connect** stays unavailable until the details and price are complete; it tests the host and reads its models; **Cancel connection** stops it; **Close** (or **Done** after success) closes the form. After it is added, the account row shows a **host details** card with the price and **Set price**, which offers the same choices and **Save**. An account saved without a price at a host that is not on this computer shows "This host has no price, so its spending is not measured and a money ceiling holds its requests." on its row, with a **Set price** button that opens that setting. **Probe this host** asks for a **Model id to probe with** and **Run probe**, which sends a small chat request, with one possible token-limit parameter retry (each request may incur usage charges) and records what Gormlin learned about how the host answers: its model listing, whether it streams usage, its reasoning field, and its token-limit parameter. The probe result and a table of those findings (Field, State, Value, Was) are shown.

The probe shows its exact command's queued, request and accounting progress separately from settings publication. **Refresh probe status** is read-only, including after a transport timeout; reopening the panel recovers retained progress. No second probe is offered while this command is known active. Capturing/settling may outlast the cooperative five-second budget because filesystem waits cannot be interrupted. The host retains the command owner until actual completion, and a failed write/sync is reported as uncertain durability rather than silently retried. See [Accounts](accounts.md) for partial usage evidence and cancellation details.

### Inside an account row

Opened, an account row shows these controls.

**Account shortname.** Shows `default` or `custom`. **Edit shortname**, then **Save** or **Cancel**. Use at most 48 bytes with no control characters. Leave it blank to restore the provider and route default. This is the short name used for the account in the model menu.

**Full input window** (OpenAI API accounts). A switch labelled `Use the full input window for <account>`. It is the starting value for conversations that have not chosen for themselves. On: those conversations run to the model's documented limit, and OpenAI bills the whole request at its long-context rate (2x input, 1.5x output) once input passes the price line. Off (the default): Gormlin compacts before input reaches the price line. A conversation can choose either way for itself, and its own choice always wins over this switch. Every model with a price line behaves this way, not only OpenAI's: the line is read from the vendor's published pricing page.

**Image generation** (OpenAI API accounts). A switch labelled `Let models generate images on <account>`. On: GPT-5.4 and newer models on this account can use OpenAI's image generation tool (`gpt-image-2.6-sunburst`). Each image is billed separately, by the token ($30 per million image output tokens), and shows in the chat. Off (the default): models on this account are told image generation is off and point you here.

**Ollama plan** (Ollama Cloud accounts). **Billing day** (1 to 31) and **Monthly credit (USD)** (a positive dollar amount, for a custom credit), then **Save plan credit**. When a plan is set the row shows a plan-credit meter; with a free plan it says `Free plan - no published dollar credit; no meter is shown.` If the billing day is not set it says `Billing day not set; period spend is unavailable.`

**Change.** One choice then **Save**. Choosing only stages the change; nothing happens until **Save**.

- **Disable account** / **Enable account**: keeps the account and its models, and stops anything from billing it until you enable it.
- **Replace key** (key-based accounts): puts a different key on the same account, payer and models. Enter it in **New key for <account>**. If the account was using a key from your environment, it then uses the pasted key instead.
- **Remove account**: deletes the account, its models and its payer lane from Gormlin, and erases the key Gormlin stored for it. Past turns keep their record.
- **Sign in** (Codex accounts): opens Codex's own login for this account. The account picks up the new sign-in within a few seconds.

**Models.** One block per route with its status, the payer, and **Refresh models** (`Finding...` while it reads). The list shows each model's name and id, with a note beside any model that cannot be used and why. Local Ollama routes also show **Pull a model**: type a model name (for example `llama3.2`), press **Pull**, and watch `Queued` / `Pulling` progress; **Cancel pull** stops it. When it finishes the model list refreshes.

**Details Gormlin keeps.** A fold-out listing the account's id, purpose, credential source, and for each route its type, generation, instance id, credential reference and payer. Useful when reporting a problem.

## Credentials

**Admin > Credentials** is the same accounts seen from the credential side.

- A line says how provider keys and MCP secrets are protected (the credential store in use). If the store reports a problem it appears as a warning in its place.
- **Add credential** opens the same form as **Add account**.
- Each row is one credential reference: a status indicator, the provider, the account name and route kind, any cause of trouble, and an expiry when the credential has one. **Replace or remove** opens the same **Change** controls as on the account row.

The Providers and Credentials sections work on the same accounts; use either.

## See also

- [Accounts](accounts.md) for choosing routes and what each bills.
- [Auto routing](auto-routing.md), which needs at least one account whose model list has been read.
- [Usage and limits](admin-limits.md) to put a ceiling on an account's model.
