# Accounts and providers

An account is one way of paying for a provider's models: a Claude subscription, an OpenAI API key, a local Ollama, and so on. You can have several, including two of the same kind (a personal key and a company key, say). Gormlin keeps them apart so you always know whose money a message spends.

You manage accounts in **Admin**, in the **Providers** section (see [Admin](admin.md)). The first-run setup does the same job for your first account; see [Install and first run](install.md).

## The routes you can choose

Every account is enrolled on one route. The **Provider** list in setup and in Admin offers these, in this order. Setup shows a chip beside the list with the chosen route's billing words (**billed to your plan**, **billed per token** or **no per-token cost**); Admin's list is the same routes in a plain dropdown.

| Provider | Billed how (setup chip) | What it needs |
| --- | --- | --- |
| Claude subscription | billed to your plan | A Claude Code sign-in on this computer |
| Claude API | billed per token | An Anthropic API key |
| OpenAI Codex | billed to your plan | The Codex program, signed in with ChatGPT |
| OpenAI API | billed per token | An OpenAI API key |
| Gemini API | billed per token | A Google Gemini API key |
| Ollama Cloud | billed per token | An Ollama API key |
| Ollama | no per-token cost | Ollama running on this computer. Signed in to an Ollama account, it also offers Ollama's cloud models |

OpenAI-compatible hosts (OpenRouter, Fireworks, or a host of your own) are added separately; see [OpenAI-compatible hosts](#openai-compatible-hosts).

A subscription route and an API route from the same company are different accounts with different bills. A Claude subscription is not the Claude API. An OpenAI API key does not spend Codex plan credit. Pick the route that matches what you want to pay with, and do not paste a subscription token into an API-key route. The Claude subscription route does not fall back to an API key: if its sign-in cannot be used, the message fails with the reason.

## Adding an account

1. Open **Admin**, then **Providers**.
2. Press **Add account**. (The **Credentials** section has the same form behind its **Add credential** button.)
3. Choose a **Provider**. A status row under the list says what Gormlin found on this computer, and the one control that route needs next appears below it.
4. Press **Connect**. The button reads "Connecting..." while Gormlin checks the account. **Cancel** stops it.

Gormlin looks for what it can find itself and only asks for what it cannot.

### Claude subscription

Gormlin uses the sign-in that Claude Code keeps on your computer (a `.credentials.json` file in your Claude folder). It reads that sign-in each time it sends. When the access token has expired it refreshes it and keeps the refreshed session in its own protected store, leaving Claude Code's file unchanged; a new Claude Code sign-in is adopted on the next use. It does not ask for a pasted token.

The status row walks down the same chain each time, offering only a step that can work on your machine:

- "Claude sign-in found": press **Connect**.
- "Claude sign-in not found" with Claude Code installed: press **Sign in**. A sign-in window opens ("Sign-in window opened - finish there, then check again"); finish there, then press **Check again**.
- Claude Code missing but npm present: press **Install Claude Code**. Gormlin shows the exact command it will run and nothing runs until you press **Run the install**.
- Neither present: "Node.js isn't installed" with a **Get Node.js** link.

Only one Gormlin account can read a given Claude sign-in. If another account already does, the form says "This Claude sign-in is already used by <account>" and offers nothing to connect, because a second account on the same sign-in would bill the same subscription twice.

### Claude API, OpenAI API, Gemini API, Ollama Cloud

These take an API key.

- If the key is already in your environment, the row reads "Key found in your environment" and **Connect** uses it. Gormlin looks for `ANTHROPIC_API_KEY` (Claude API), `OPENAI_API_KEY` (OpenAI API), `GEMINI_API_KEY` or `GOOGLE_API_KEY` (Gemini API) and `OLLAMA_API_KEY` (Ollama Cloud).
- When it finds a key, a choice appears: **Which key should this account use?** with "The key found in your environment" and "A different key I paste". Use the second for a separately paid account, for example a company key while your personal key sits in your shell profile.
- If it finds none ("No Claude key found on this machine" and similar), a key field appears. It says where to get a key and links the provider's key page: Anthropic Console (`sk-ant-...`), the OpenAI platform (`sk-...`), Google AI Studio (`AIza...`), or Ollama's account settings (copied in full, no fixed prefix). The field hides what you type.

Connect checks the key with the provider before it saves the account.

Gormlin refuses a second account that would pay the same bill twice. If an account already uses the key in your environment, or the exact key you pasted, the form names that account and asks you to paste a different key or use the existing one.

### OpenAI Codex

Codex is a program on your computer that signs in with your ChatGPT account. Gormlin finds it and talks to it.

- "Codex found": press **Connect**. The form also shows the resolved program path.
- "Codex not found": press **Install Codex** (Gormlin shows the exact install command first), **Choose a different file** to point at a Codex program with the system file picker, or **Check again**. There is also a **Get Codex** link.

Sign-in works per account. The first Codex account uses the ChatGPT login Codex already has on this computer (sign in to Codex first if you have not). Every further Codex account gets its own sign-in folder, so a home ChatGPT plan and a work one never share a login. After **Connect**, open that account in Admin, then **Providers**, and press **Sign in** on it. A sign-in page opens in your browser; finish there. The account picks the new sign-in up within a few seconds.

Gormlin tells you when a Codex account cannot bill the plan you meant. The account row and the chat will say if it is not signed in yet, if its sign-in is not a ChatGPT login (it may be an API key, which has no subscription), if its sign-in cannot be read, if it shares a sign-in folder or a ChatGPT login with another account, or if its login moved to another ChatGPT account outside Gormlin's **Sign in**. The account row shows only a short fingerprint of the login (for example "Codex sign-in - login ab12cd"), never your identity.

### Ollama

The Ollama on this computer is one account. It lists the models that Ollama holds, which are free, and, when that Ollama is signed in to an Ollama account, Ollama's cloud models, which use that account's plan. The form says which: "Includes cloud models, which use your Ollama plan." or "Local models only. Sign in to Ollama for cloud models." If you sign in to Ollama later, choose **Ollama** in Add account again and **Connect** adds the cloud models to the account you already have ("Adds cloud models to <account>.").

- **Ollama** needs Ollama running on this computer ("Ollama is running"; otherwise "Ollama isn't running" with a **Get Ollama** link). An optional **Endpoint** field lets you use a second Ollama on another port, for example `http://127.0.0.1:11435`. Leave it empty to use the one Gormlin found. The endpoint must be `http://`, point to this computer (`localhost`, `127.0.0.1` or `[::1]`), and have no path; a host on another machine is refused on this route.

On a local account, the model list has a **Pull a model** field and a **Pull** button to download a model through Ollama, with **Cancel pull**. It downloads onto the Ollama set under **General**, **Embedding ollama URL**.

### OpenAI-compatible hosts

Press **Add an OpenAI-compatible host** on the Providers page. In first-run setup these hosts sit in the same Provider list under **OpenAI-compatible hosts**, with the chip "Billed by the host".

1. Choose a **Host**: OpenRouter, Fireworks, or Custom host. The first two fill in the base URL.
2. Enter a **Display name**, the **Base URL** (for example `https://host.example/v1`) and an **API key**. The key is not shown again and is not kept in the form after Connect.
3. Choose a **Price source**. A host that is not on this computer needs a price, so the choices depend on the base URL:
   - "Use the host's published pricing page (shown under Published model pricing)", offered only for a host whose published price page Gormlin reads (Fireworks), and chosen for it to start with. Every request and Palace embedding on the account is valued from the Fireworks card under **Published model pricing**, at the standard tier, under the model's full id (for example `accounts/fireworks/models/kimi-k3`). A model the page does not name is unpriced.
   - "Use the price the host publishes", offered only for a host whose price list Gormlin reads (OpenRouter), and chosen for it to start with.
   - "I type a price per million input and output tokens" (two fields appear: **Input dollars per million tokens** and **Output dollars per million tokens**). Type 0 in both for a host that is free. Both must be numbers of 0 or more.
   - "No price: runs on this computer", offered only when the base URL is on this computer (`localhost`, a name ending in `.localhost`, an address starting `127.`, or `[::1]`), and chosen for it to start with. Such a host runs the model on your own hardware.

   If you change the base URL from this computer to somewhere else while "No price" is chosen, the form switches to a typed price with empty fields and says "A host that is not on this computer needs a price. Enter one, or 0 if it is free."
4. Press **Connect**. It stays unavailable until the host details and the price are complete. On success it reads "Connected. N models found." (or says the host did not list its models). **Cancel connection** stops a connect in progress.

Gormlin refuses to save a host that is not on this computer without a price, with that same sentence. An account saved before this rule still works, but its row says "This host has no price, so its spending is not measured and a money ceiling holds its requests." with a **Set price** button.

Open the host's account row and you will see a host panel with the host name, the base URL's host, the price (Published pricing page, Host price list, Typed price with its two amounts, or No price) with **Set price**, and a table of what Gormlin has learned about the host's dialect (model listing, tool calling, streamed usage, and so on), each marked Declared, Observed or Unknown. **Probe this host** asks for a model id (**Model id to probe with**) and **Run probe** sends a small chat request, with one retry if the host rejects the token-limit parameter. Each request may incur usage charges and has a separate shared usage attempt; the report distinguishes pending, recorded and uncertain recording. Until a probe runs, unknown facts are assumed to follow the OpenAI Chat Completions shape.

**Set price** opens the same price choices as the add form for where this host is, then **Save** (unavailable until the price is complete) or **Close**. Only the price changes, and the next request is priced from it; it reads "Price saved: ... New requests are priced from it."

The panel remembers the command before sending it, shows queued and accounting progress, and reads that same outcome after a delayed reply or reopening the panel. **Refresh probe status** only reads the outcome; it never sends another paid request. **Run probe** stays disabled while that command is known active. Temporary command history does not survive a host restart.

Capturing or settling usage can wait on noncancelable filesystem work. The host keeps the command and its resources until the writer actually returns, including during shutdown; five seconds is a cooperative accounting budget, not a guaranteed return time. A write or sync error means durability is uncertain, not that nothing was written. Gormlin does not retry the append or chat to repair accounting. Cancellation during this wait stops later probe/publication work after the writer returns without erasing successful provider evidence.

Usage fields replace earlier cumulative values; they are never summed across chunks. Earlier numeric evidence survives a later partial, null or invalid replacement, but is not presented as a qualified final total. Numeric usage in a complete bounded HTTP error body is retained too; the request still failed. Account-wide credit information is separate from these request measurements.

## What an account row shows

Each account is one row on the Providers page. The row's heading shows a status glyph and word, the account name, the provider and route kind (for example "Claude - subscription", "Codex - native", "Ollama - cloud via local"), where its credential comes from, and **Payer:** with the billing lane. Then one line per route: "Ready - credential resolved - 12 models listed 3 mins ago", "Ready - signed in", "Needs attention - <cause>", "Not checked yet", or "Disabled".

Open the row to see:

- The account's **shortname** (see below).
- On an OpenAI API account only: **Use the model's full input window** and **Let models generate images** (see [OpenAI API options](#openai-api-options)).
- On an Ollama Cloud account: the plan credit settings (see [Plan credit](#plan-credit)).
- The **Change** buttons: **Disable account** (or **Enable account**), **Replace key** (key-based accounts only), **Remove account**, and **Save**. Choosing one only stages it; nothing happens until you press **Save**. Codex accounts also have **Sign in**.
- The models each route lists, with a **Refresh models** button per route.
- A **Details Gormlin keeps** section with the exact account id, route type, route generation, credential reference and payer.

What the Change buttons do:

- **Disable account** keeps the account and its models but stops anything from billing it until you enable it again. A disabled account's models stay in the chat model menu but are marked unavailable (a chosen one reads "Model unavailable: its provider account is disabled. Choose another model.").
- **Replace key** puts a different key on the same account, payer and models. Gormlin checks the new key with the provider and reports how many models it listed. If it cannot reach the provider it says so and the next request will show whether the key works. On an account that read a key from your environment, the pasted key is used instead from then on.
- **Remove account** deletes the account, its models and its payer lane from Gormlin, and erases the key Gormlin stored for it. Past turns keep their record of what the account billed. If the removed account held your default model, the default is cleared and Gormlin tells you to choose a new one; saved fallback steps that used its models are removed. For a Codex account, the sign-in folder Gormlin kept for it is erased too; the Codex program's own sign-in is left alone.

**Refresh** at the top of the page re-reads the provider status; the status beside it shows the overall state.

### Account shortname

The shortname is the short name that prefixes each model in the chat model menu, so you can tell which account a model is on: "Claude - subscription - <model>". You do not have to set one. Gormlin builds a default from the route: "Claude - subscription", "Claude - API", "Codex", "OpenAI - API", "Gemini - API", "Ollama - local", "Ollama - cloud". If two accounts would get the same default, the later one gets " - connection 2", " - connection 3" and so on.

To set your own, open the account row, press **Edit shortname**, type up to 48 bytes with no control characters, and press **Save**. Leave it blank to go back to the default. The row shows whether the current name is "custom" or "default". A custom name that matches another account's name is refused. A shortname is only a label; it does not decide who pays.

## Who pays

Selecting a model never changes the account. Each model in the model menu belongs to one account, and the chip shows both (the shortname, then the model). If you have a Claude subscription and a Claude API account, you will see the same Claude models listed twice, once under each shortname. The one you pick is the one that is billed.

<!-- recheck: model-menu -->
The model menu, the chip beside the composer and Auto's per-account rows are covered in [Chat](chat.md) and [Auto routing](auto-routing.md). What matters here is that the account travels with the model choice.

You can see who pays in three places:

- **The payer lane** in the usage strip in the composer area, for example "subscription lane", "metered-api lane" or "local lane". Hover it for the account and billing lane. It describes the configured setup for this chat; it does not confirm what has been billed. It reads "no lane" when no model is chosen, when the chat is on a pool, or when the setup is still being read.
- **Each reply's route label**, which names the model, the account and the payer ("subscription", "API" or "local"). It says "account changed during this turn" if a fallback moved a turn to another account, and shows a subscription allowance pill when the provider reports one (for example "5h 40%" and "7d 12%").
- **A notice before you send** when the selected account has a problem: it is disabled ("<account> is disabled in Admin > Providers. Enable it there, or choose another model."), or a Codex account's sign-in needs attention.

## Model lists

Models come from the provider account itself. When you open an account row, or add an account, Gormlin reads that account's model list. **Refresh models** reads it again. Listing models does not send a message.

- A model the provider lists but marks unusable stays in the list with its reason beside it.
- A saved model that the current listing does not confirm still sends, and the model chip marks it: "not in current model list", or "Model unavailable: ..." when its provider account or route was removed or disabled. While the listing is still being read, no mark is shown.
- If a listing fails, the row shows the cause. A listing taken before you changed the account's settings is marked as out of date and asks you to refresh.

The chat model menu shows each model's context size and price under its name ("$3 in / $15 out per 1M", or "unpriced" when no price is known). The price comes from the model's known listing and is shown only when both input and output prices are known.

## OpenAI API options

Two settings live on OpenAI API accounts only.

**Use the model's full input window.** Off by default. Some models charge a higher rate once a request's input passes a size boundary, the price line (OpenAI: 272,000 input tokens; Anthropic's Haiku 5.5: 100,000), which Gormlin reads from the vendor's published pricing page. By default a conversation compacts before input reaches that line, for every model that has one. This switch is only the starting value for conversations that have not chosen for themselves: turn it on and those conversations run to the model's documented limit, and OpenAI then bills the whole request at its long-context rate (2x input, 1.5x output) once input passes the line. Each conversation can choose for itself between compacting at the price line and using the full window, and that choice, once made, wins over this switch whichever way it points. Routes that are not billed per token (for example the Codex subscription) have no price line and are never capped. If Gormlin has not yet read a vendor's pricing page, models of that vendor have no price line and are not capped until it has. See [Chat](chat.md) for compaction.

**Let models generate images.** Off by default, per account, because OpenAI bills generated images separately from the chat model's tokens. Turn it on and GPT-5.4 and newer models on that account can use OpenAI's image generation tool (Gormlin pins `gpt-image-2.6-sunburst`). OpenAI bills that model by the token ($30 per million image output tokens) and publishes no per-image price. Gormlin prices each image from the token counts OpenAI reports for it, at the rates on OpenAI's pricing page; if OpenAI reports no counts for a turn, Usage names that image as unpriced. A change applies to new messages.

While it is off, an **Images off** chip sits beside the composer's model chip. Click it to open Admin. If you ask for an image, the model answers "Image generation is off for this account - enable it in Admin -> Providers."

Images the models make show inline in the chat; click one to open it full size, or use Download. The other routes:

- **Gemini API:** pick a Gemini image model (for example `gemini-3.1-flash-image`). It answers with images. Gemini 3 image models draw interim "thought" images while they think; Gormlin skips those and keeps the final image.
- **OpenAI Codex:** images Codex generates in a turn appear in the chat after its image generation step.
- **Claude, Ollama and Gemini text models:** no built-in image output. The model uses an image-capable tool if the chat offers one (for example an MCP image server), and otherwise says it cannot.

## Plan credit

Ollama Cloud accounts can show how much of your monthly plan credit you have used. Gormlin cannot read your Ollama bill, so you tell it your plan.

On an Ollama Cloud account row (either route), set **Ollama plan** to Plan not set, Free, Pro, Max, Team or Custom, enter the **Billing day** (1 to 31), and for Custom the **Monthly credit (USD)**. Press **Save plan credit**.

Once set, the row and the Usage view show a bar like "<Plan> plan - $X estimated of $Y credit used - resets <date>". It is an estimate from Ollama's published rates, not an actual charge, and it says "At least" when some requests could not be priced. Free shows "Free plan - no published dollar credit; no meter is shown." Without a billing day it says "Billing day not set; period spend is unavailable." Over the credit, it says "Over plan credit by $X - billed at the same rates".

Claude and Codex subscriptions have no dollar meter. They show the provider's own allowance windows instead (5-hour and weekly percentages), in the reply label and in the Usage view's **Subscription allowance** section. A window the provider did not report is left out, never shown as 0%. If a turn was billed as paid extra usage while your included allowance still had room, the reply says so.

## Where credentials are kept

Gormlin never shows a key after you enter it.

- **Pasted keys** are stored in your operating system's protected store: Windows DPAPI on Windows, the Keychain on macOS, the Secret Service on Linux. **Admin**, then **Credentials** says which is in use: "Provider keys and MCP secrets are stored in <store>."
- If that store fails, Gormlin does not refuse your key: it keeps it in plain text so you are not locked out, and **Credentials** shows a notice naming the key and the cause ("... is stored unprotected: ... failed: ..."). Fix the store and the notice clears when the key is protected again.
- **Keys from your environment** are never copied. Gormlin reads the variable each time it needs it. To change one, change the variable and relaunch Gormlin, or use **Replace key** to paste a different one.
- **Claude Code and Codex sign-ins** stay in their own files; Gormlin reads them where they are. A refreshed Claude session is kept in Gormlin's own store and Claude Code's file is left alone.
- Removing an account erases the key Gormlin stored for it.

The **Credentials** section lists each credential with its account and state, and for each an expiry line:

- Environment and pasted keys: "Does not expire".
- Local Ollama: "Does not expire (no credential)".
- Sign-ins (Claude, Codex): "Access token expires <time> (refresh-token expiry is not recorded)", or "Access token expired <time>; it is renewed from the refresh token on next use (refresh-token expiry is not recorded)". Gormlin shows only the access token's expiry because neither sign-in file records when the refresh token ends. If the expiry cannot be read, the line says "Expiry unreadable" and why.

Each row also has **Replace or remove**, the same controls as on the Providers page.

## Usage and what it costs

The usage strip in the composer area shows today's totals ("Today", tokens in and out, and an estimated cost). Press **Usage detail** to open the **Token usage** window. It has the date and account filters under **Scope**, and:

- **Tokens** and **Estimated API cost** for the day, and **Active sessions**.
- **Where it went**: tokens by lane (Local, Subscription, Metered).
- **Subscription allowance** per subscription account.
- **By provider**, **By agent** and **Session history** tables, with an **Est. cost** column.
- **Published-price estimates for the full selected window** and a per-attempt breakdown for the evidence page you are on.
- **Usage history**: the last 30 or 90 days as graphs, with the daily values as a table, and a session budget table.
- **Subscription period comparison**: compare a known fixed charge, which you record yourself with the amount and a statement reference, against the API-equivalent value of what you used in that period. Gormlin never guesses a subscription price.
- Under **Observation and accounting details**: exact UTC bounds, token counters, and **Provider billing reports** when a billing source is configured.

Treat every cost figure as an estimate:

- It is calculated from the provider's published prices, not an invoice. It may miss discounts or regional pricing.
- For a subscription it is shown separately as "API-equivalent": what the same tokens would have cost on the API. That is not what you spent.
- Local Ollama use is local inference and has no cost.
- An Ollama Cloud figure says "estimated from Ollama's published rates, not an actual charge".
- Through the Ollama on this computer, Gormlin reads where Ollama says the model runs just before each request: a model Ollama lists as running on Ollama's cloud is priced at Ollama's published rates, and a model Ollama holds on this computer has no cost, whatever its name. Only when Ollama's model list could not be read does the name decide: a name ending in `:cloud` or `-cloud` counts as a cloud model.

A request Gormlin cannot price is counted, not hidden. The totals say "N unpriced" for requests with no usable price and "N partially priced" where some parts (for example OpenAI image-model prompt tokens) could not be priced, and a dollar figure with unpriced requests is a lower bound ("valued subtotal"). When a provider reports no usage for a request, Gormlin prices it from its own token count and says "N estimated from the host's token measurement (provider reported no usage)".

A model is unpriced when no published price covers it, for example a model the vendor's price page does not list, or an OpenAI-compatible host that is not on this computer and was saved without a price before Gormlin required one (use **Set price** on its row). The model menu shows "unpriced" for it. An OpenAI-compatible host on this computer set to "No price" runs on your own hardware: its requests count as local and are not valued. A typed price of 0 is a price: those requests are valued at $0.

**Published model pricing** (Admin, **Usage & limits**) shows where prices come from. It has one card each for OpenAI, Anthropic, Gemini, Ollama and Fireworks, with the current observation, the last successful snapshot, the last refresh failure, the effective date and the source URL, plus **Refresh official source** and **Refresh status**. The host checks at startup and on a schedule the panel states, refreshing a source when its last good snapshot is too old. You can also inspect a retained estimate by id.

## Spending ceilings

An estimated-cost ceiling stops a runaway bill on a metered account. In **Admin**, **Usage & limits**, open **Policy limits** ("Set a limit for this route and model"), choose the route and model, and set **Ceiling unit** to **Estimated API cost**.

Fill in:

- **Enabled** (a new rule starts disabled).
- **Estimated API cost ceiling** (a decimal amount).
- **Currency** (a three-letter code such as USD).
- **UTC start** and **UTC end** for the period it covers.

Press **Save estimated-money limit**. **Refresh estimated API cost** shows the amount measured so far in that window, whether it is complete, and any gaps. A ceiling applies only to metered API work. For subscription and local work the panel says "Not applicable to subscription work" (or local). The same page offers request-count and elapsed-time ceilings.

When a message would go past a ceiling, Gormlin holds it and asks you. The ruling card shows what was measured against the ceiling and gives three choices: **Raise the ceiling** (enter a higher amount first), **Send once**, or **Cancel**. Nothing is sent until you rule. [Admin](admin.md) covers the rest of Usage & limits and Alerts & Ceilings.

Session-budget rows distinguish **complete measured**, **partial**, **estimated**, **partial estimated**, and **unavailable** evidence. Input and output are counted once; cache, reasoning and total counters are not added again. Recorded and host-estimated subtotals are shown separately, including real recorded zero. Missing counters never become zero or a healthy percentage. Only complete measured coverage supports **Within budget**; other percentages are qualified by their evidence.

Session replay coverage is separate from the 30/90-day graphs: startup loads the newest 24 month files and retains at most 20,000 conversations. Omitted month files, unreadable files or records, a failed file listing, and a reached conversation bound are disclosed beside session standing. Unknown global gaps are not assigned to invented per-conversation missing counters. A conversation absent from a partial or truncated listing may still have usage. If a refresh fails, the last successful figures remain visibly stale; refreshing does not reset the chosen date range, currency, expanded daily table or keyboard focus. Live budget edits update idle conversations without another provider request, and never hold turns.
