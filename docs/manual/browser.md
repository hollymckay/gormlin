# The Browser

Gormlin has a real web browser built in (Chromium, through CEF). It lives on the **Browser** stage tab, next to your chats. You use it like any browser, and your agents can use it too, with you able to take the wheel at any moment.

This page covers the tab strip, the address field, find, zoom, history, bookmarks, downloads, page prompts, secure tabs and single sign-on, agent control, Mac window sharing, and site tools (WebMCP).

## Getting to the Browser

The **Stage** tab bar holds the surfaces that sit beside Chat.

<!-- recheck: header-ui -->
In the wide layout the tabs run Board, Browser, Jobs, Admin. When the window is too narrow for a split, Chat joins the bar as the first tab and the order becomes Chat, Board, Jobs, Browser, Admin. Click **Browser** to open it. Teams is not part of this release and does not appear.

The Browser keeps running while you look at another tab: pages keep loading, and an agent that is browsing keeps going.

## Tabs

The tab strip sits at the top of the Browser, labelled "Browser tabs". Each tab shows the page's icon (a spinner while it loads, a placeholder when the page has none) and its title ("New tab" until the page has one).

<!-- recheck: header-ui -->
### Open, switch, close

- **Open new tab** (the plus button at the end of the strip, or Ctrl+T) opens a blank tab on Gormlin Home.
- **New secure tab** (the lock-with-plus button beside it, or Ctrl+Shift+N) opens a [secure tab](#secure-tabs).
- Click a tab to switch to it. Ctrl+Tab and Ctrl+PageDown go to the next tab, Ctrl+Shift+Tab and Ctrl+PageUp to the previous one, Ctrl+1 to Ctrl+8 jump to that tab, and Ctrl+9 jumps to the last.
- Click the close mark on a tab, or press Ctrl+W, to close it. A page with unsaved work asks first ("Leave this page?", see [JavaScript and page dialogs](#javascript-and-page-dialogs)).
- Closing the sole ordinary tab keeps that same tab and native browser, then asks it to navigate to the local Home page. The result reports navigation being issued, refused, or uncertain, not a completed tab close. Reopen can return its prior page in that same untouched Home tab. If the native browser actually closes, Gormlin may need to create a replacement Home tab.
- Closing the last secure tab follows the page's real close/Leave/Stay flow. Its session, including secure popups, must actually retire before ordinary Home is restored. Stay keeps the surviving secure session alive. If retirement or Home creation is still pending or fails, the Browser says so rather than claiming the secure data is gone.

The Browser save status distinguishes changes waiting to be saved from a completed session save. A failed save retains the latest session for retry and warns that a restart may restore the older copy; **Retry session save** retries that current snapshot. Quitting does not discard a failed snapshot or report it saved just because it was queued.

Quit opens the Browser stage once for that close attempt so page and popup Leave/Stay prompts are reachable. A matching Stay cancels the attempt, preserves surviving pages and save/response owners, and reconciles pages that actually closed. It does not reopen closed pages or replay interrupted work. A later view or focus choice is not overridden by old quit updates. Prompt responses and save-retry controls remain available while closing. Pending close or session-save failures keep the application open with a retry action; an elapsed wait is never permission to force-close. A terminal best-effort secure-cookie save failure is reported separately and preserves the older jar. Native CEF shutdown runs once, only after actual browser, pending-creation and required window owners have drained and remaining callback ownership has safely transferred. Outer application owners remain held through the required save and native retirement joins. This is intended source behavior; native cross-platform operator and WCAG AA qualification remain pending.

On a Mac the same chords use Command instead of Ctrl. The [keyboard page](keyboard.md) has the full list.

### Reorder and pin

- Drag a tab left or right to reorder it, or press Ctrl+Shift+PageUp / Ctrl+Shift+PageDown to move the current tab one place.
- Right-click a tab for **Tab actions**: **Pin tab** (or **Unpin tab**), **New tab**, **New secure tab**, **Close tab**, **Close other tabs**.
- A pinned tab shrinks to its icon, stays at the front of the strip, and has no close mark. Unpin it before you close it. **Close other tabs** leaves pinned tabs open.

### Restore

- **Reopen closed tab** (Ctrl+Shift+T, or in the Browser menu) brings back the most recently closed tab at its last address, pinned or not.
- Gormlin remembers your open tabs, their order, the active tab and recently closed tabs between runs, and brings them back at the next start. Secure tabs are never saved or restored.

### Answer tabs

When you ask an agent about a page from the address field (see below), the answer opens in its own tab at the end of the strip, labelled "Answer", followed by its state. It is not a web page; it is the agent's reply with its sources.

## The address field

One field does three jobs. The button at its left says which one is active: **Page**, **Ask** or **Command**. Press Tab in the field (or click the button) to cycle through them. The field's placeholder changes with it.

- **Page** (the default): type an address or search words. Something that looks like an address (it has a scheme, or a dot and no spaces) navigates there. Anything else offers a search with your search engine. Suggestions appear in groups headed NAVIGATE (open tabs, bookmarks, history), SEARCH and COMMAND.
- **Ask**: start with `@` and an agent's name, for example `@name why is this slow`, or type a question and pick an "Ask ... about this page" suggestion. The agent reads the page you are on and replies in an answer tab. With nothing after the name it asks for a summary. See [Chat](chat.md) for the agents themselves.
- **Command**: start with `>` and pick a command: Reload page, Stop loading, Go home, Open new tab, New secure tab, Reopen closed tab, Pin current tab.
- Start with `/` to force a search.

Press Ctrl+L to jump into the field; Escape puts the page's address back. The Back, Forward, **Reload** (it becomes **Stop loading** while a page loads), and **Home** buttons sit to its left. Home opens the Homepage set in [Admin](admin.md) under General, Browser. The search engine is set there too, as **Search engine URL prefix**.

**Stop loading** cancels the selected page’s load even while an agent has browser input. It is also available in the Browser menu.

A padlock appears in the field for https pages. For a secure tab it shows a **Secure** badge instead.

If the Browser says "Browser input is unavailable until human ownership is observed," an agent is driving. See [Agent control](#agent-control-and-take-the-wheel).

## Find in page

Press Ctrl+F (Command+F on macOS). A **Find in page** bar opens. The page moves to the first match as you type, and the bar shows the match count ("3 of 12", or "No matches"). Enter goes to the next match, Shift+Enter to the previous one, and the **Prev** and **Next** buttons do the same. Press Escape or **Close** to close it; the bar holds the same text when you open it again. Each tab keeps its own search. A site with its own find (Google Docs, a code editor) gets the key first.

## Zoom

With focus in the Browser, Ctrl+Plus, Ctrl+Minus and Ctrl+0 zoom the page, not Gormlin itself. While a tab is zoomed, a percentage badge sits in the address field; click it to reset (**Reset zoom**, Ctrl+0). When you are outside the Browser, the same keys change the size of Gormlin's own interface.

## Right-clicking a page

Right-click a web page for Chrome's menu, with the items that fit where you clicked:

- **An empty part of the page**: **Back**, **Forward**, **Reload**, and **View page source**, which opens the page's source in a new tab. Ctrl+U (Cmd+Option+U on a Mac) does the same with focus in the page or the Browser toolbar, unless the page uses that key itself.
- **Selected text**, on the page or in a field: **Copy**, and **Search the web for "..."**, which opens a new tab searching your search engine (the **Search engine URL prefix** in Admin, General, Browser) for the selection.
- **A text field**: Chrome's edit commands (**Undo**, **Redo**, **Cut**, **Copy**, **Paste**, **Paste as plain text**, **Select all**) and, on a misspelled word, its spelling suggestions and **Add to dictionary** (left out in secure and private tabs, because an added word is saved on your disk). The Spell check and Writing direction submenus are not shown.
- **A link**: **Open link in new tab** and **Copy link address**.
- **An image**: **Copy image**, **Save image as...** (not in a secure tab) and **Copy image address**.
- Every page's menu ends with **Gormlin Home**, which loads Gormlin Home in that tab.

A tab opened from a secure tab's menu is a secure tab. Chrome's other page items, such as Save as, Print, Cast, Translate and Inspect, are not offered.

## History and the library

### Trail (history)

The sidebar on the left of the Browser is the **TRAIL**. It lists pages you have visited, newest first, with how many times and when. It also lists the questions you asked and the answers you got.

- Click a page to go to it.
- The small x beside a page removes it from history.
- **Clear history** asks you to press it again ("Confirm: clear all history") before it deletes everything. There is no undo.
- Ctrl+H, or the **Show history** button when the sidebar is collapsed, opens it. Drag its edge, or use the arrow keys on the edge, to resize it. Its default width and whether it starts collapsed are Admin settings under General, Browser.

#### The first start clears old history

Versions before December 8, 2026 also saved the pages visited in secure tabs with single sign-on, and those entries look the same as ordinary ones. So the first time you start a version with this cleanup, Gormlin deletes **every** saved visit, ordinary ones included, whichever version saved it. It happens once. Visits after that are kept as usual, and secure tabs save none. If you go back to a version from before December 8, 2026 and use secure tabs with single sign-on there, that version saves those visits again, and a later upgrade does not delete them: use **Clear history**.

Bookmarks, open and recently closed tabs, downloads, answers and settings are not touched. Palace backups you made earlier still contain the old visits; delete those backup folders if you do not want them.

The log has one receipt with the number removed: `msg="legacy browser history cleared" ... removed=<count>`. If the visits cannot be deleted, the Browser does not start and does not load them. It says why and keeps retrying. Check that the disk has free space and that Gormlin can write to its Palace folder (**Admin > General > Memory palace**), then restart Gormlin.

### Bookmarks

- The star in the toolbar is filled when the page is bookmarked, however long ago you saved it. Click the empty star (**Bookmark current page**) or press Ctrl+D (Cmd+D on a Mac) to save the page. Ctrl/Cmd+D on a page that is already bookmarked keeps the bookmark; only a click on the filled star (**Remove bookmark**) removes it. A blank page cannot be bookmarked.
- Ctrl+Shift+O, or **Bookmarks** in the Browser menu, opens the **BOOKMARKS** list, newest first, with a **Filter bookmarks** box. Click one to open it in the current tab; **Remove** deletes it.

History and bookmarks are kept between runs in Gormlin's memory store (the palace). See [Memory](memory.md).

### Site icons

Each tab's icon is fetched by Gormlin itself from the address the page names (http and https only). If the icon is missing or cannot be read, you see a placeholder.

## Downloads

A download saves straight away, with no dialog, into your system **Downloads** folder. The one exception is **Save image as...** in the right-click menu: it opens your operating system's Save As dialog with the file name filled in. The dialog starts in the folder you last saved to with it, or in your home folder the first time after Gormlin starts (not in the download folder). Pick another folder or name if you like; the Downloads panel shows and opens the file you chose, and cancelling the dialog saves nothing. To use another folder, set **Download folder** under **Admin > General > Browser**; it must be an existing folder Gormlin can write to (it is checked when you save the setting and again at every download). A file keeps the name the site gave it; if that name is taken, Gormlin adds (1), (2) and so on.

If the folder is missing or cannot be written, the download stops before saving anything and its row says why ("Not saved: the download folder does not exist (D:\Downloads)...").

The **Downloads** button (a tray icon, Ctrl+J) opens the **DOWNLOADS** panel. A badge counts downloads still running. Each row shows the file name, progress and status ("Done, 4.2 MB, saved in C:\Users\you\Downloads", "Cancelled", "Failed ...", "Not saved: ..."), and its buttons:

- **Open**: opens the finished file with the program your system uses for it.
- **Show in folder**: reveals it in your file manager.
- **Pause** / **Resume** and **Cancel** while it runs.
- **Clear finished** empties the finished rows.

The panel lists only downloads started since Gormlin launched (at most 100). Chromium keeps its own older records, which Gormlin cannot read. Chromium's own download bubble is switched off so this panel is the one place to look. Secure tabs cannot download at all.

## Page permission prompts

The choices below describe the [accepted page-consent contract](../../contracts/catalog/browser-page-consent.v1.md). Native Once, storage-access and exact-source app-link hooks are not yet complete in the stock browser build. Runtime, cross-platform and WCAG AA qualification remain pending; this section is not a claim that those paths are finished.

When a site asks for something such as your camera, microphone, location or notifications, a bar appears above the page, never over it: "**example.com** wants to use your camera." Four buttons answer it:

- **Allow once**: approve only the current request, without remembering approval for future requests in Gormlin or Chromium. Any resulting resource follows its normal browser lifetime; this is not a promise to revoke every resource when the document changes.
- **Always allow**: yes, and remember it for this exact site origin and permission in ordinary browsing.
- **Block**: no, and remember it for this exact site origin and permission in ordinary browsing.
- **Not now**: dismiss this request without saving a choice; later requests may ask again.

If other tabs are waiting on a prompt you see a note counting them. The prompt for a hidden tab waits until you switch to it. Arriving requests are announced without taking keyboard focus or making a choice. Use Tab to review them; an answer applies to the displayed request revision, not a newer replacement.

Permission outcomes and recovery are separate from remembered choices. **Retry current settings** reconciles current choices without replaying an old grant or launch. Dismissing an outcome or finishing cleanup does not mean an earlier resource stopped or an application handoff was undone. Native or operating-system restrictions can still deny a request you approve.

A site you allow to know your location gets it from your computer's own location service, the one other apps use:

- **Windows**: Windows location, under Settings > Privacy & security > Location. Location services and "Let desktop apps access your location" must both be on. If Windows asks whether Gormlin may use your location, answer that too.
- **macOS**: Location Services. The first time a site asks, macOS asks whether Gormlin may use your location.
- **Linux**: the desktop's location service, through xdg-desktop-portal and GeoClue (on GNOME, **Location Services** under Settings > Privacy). Chromium's Google location service is not used.

On Windows and Linux, when the system will not give a position, the location prompt says so under its buttons: "Location is turned off for apps in your system settings, so the site will get no location even if you allow it." On Windows an **Open location settings** button opens that settings page; turn location on there, then answer the prompt. On Linux, when xdg-desktop-portal or GeoClue is missing, the note reads "This computer has no location service running for apps ...". A site you have already allowed does not ask again, so while location is off it gets no position and no note appears.

A link to another application, such as an email address or a meeting link, asks the same way: "**example.com** wants to open Mail." with **Open Mail once**, **Always open**, **Never** and **Not now**. Open once approves only that request without remembering approval for future links. The page stays where it was. A link the page opens in a new tab or window asks on the page's own tab and opens no tab or window, so no empty tab is left behind. The same goes for a blank tab or window the page opened and then sent to such a link: the page's own tab asks, and the blank tab or window closes. A tab or window that had already shown a page of its own stays open. When no application on your computer handles the link, nothing is shown.

The pending app-link request belongs to the exact document that initiated it, not the tab displaying the prompt or another page with the same address. When the browser observes navigation, replacement, close or process loss that invalidates that source, it withdraws pending lookup, choice and prompt work. Source identity, request revision and the current rule are rechecked after waits and immediately before the final operating-system handoff is admitted. This is browser-observed withdrawal, not an instantaneous cross-process revocation guarantee. A handoff already admitted is not undone or retried to resolve uncertainty; operating-system acceptance is not proof of delivery to the application.

Saved ordinary-browsing answers are listed under **Site permissions** in the Browser menu ("Saved site permissions"), each with **Forget**, which removes the remembered decision for future requests without undoing earlier effects. The same list is in [Admin](admin.md) under Tools & Sandbox, in the Security section, headed "Site permissions". Neither saved Allow nor saved Block choices carry over into secure browsing.

Pop-up windows a page opens are attached to its tab. A note says how many are open and from where, and they close with the tab.

## JavaScript and page dialogs

<!-- recheck: js-dialogs -->
When a page shows an `alert`, `confirm` or `prompt`, Gormlin shows it over the page: "**example.com** says" with the page's text, **OK**, and **Cancel** for a confirm or a prompt. Enter answers OK and Escape answers Cancel. A dialog on a tab you are not looking at waits for that tab.

A page with unsaved work, such as a half-filled form or an unsaved editor, can ask before you leave it. Gormlin then shows "**Leave this page?**" with the page's message (or "Changes you made may not be saved."), **Leave** and **Stay**. Reloading such a page asks "**Reload this page?**" with **Reload** and **Stay**.

- **Closing a tab asks first**: the close mark, Ctrl+W (Cmd+W on a Mac), **Close tab** and **Close other tabs**. **Leave** closes the tab. **Stay** keeps the tab with everything typed in it. A tab that asks while you are looking at another comes to the front so you can answer it; with **Close other tabs**, each tab that asks comes up in turn. Tabs with nothing to lose close without asking.
- **Quitting asks every tab the same way.** On Windows and Linux, closing the Gormlin window asks each open tab; the window closes once every tab has agreed. **Stay** on any tab cancels the quit: Gormlin stays open and usable, the tab you stayed on keeps its work, and tabs that had already closed are in **Reopen closed tab**. On a Mac, if such a prompt cancels a quit, Gormlin stays open and usable; a later quit starts fresh.
- When an agent closes a tab that asks, the agent can answer the question, and so can you: your **Leave** or **Stay** acts at once, even while the agent is browsing.
- File-chooser dialogs the page opens are Chromium's own.

## Secure tabs

A secure tab is for sites you need to keep away from everything else in Gormlin: an internal claims portal, say, that agents must not read or drive. Screen-capture protection depends on the platform, as described below. Secure tabs keep no history. Open one with the lock-with-plus button, Ctrl+Shift+N, or **New secure tab** in the tab menu or Browser menu. It shows a lock icon, a **Secure** badge in the address field, and a status line under the toolbar.

### What a secure tab keeps apart

- **Agents cannot see or drive it.** No read, click, typing, screenshot, tab listing or any other action. An agent that tries gets "This is a secure tab; agents can't read or drive it." The same goes for page text, structure, URL, title and form data.
- **Separate retention rules.** You cannot bookmark a secure page or ask an agent about it, and secure tabs are not restored after a restart or offered by Reopen closed tab. No secure tab keeps history. Sealed sessions can save cookies in the encrypted jar; incognito sessions have no cookie jar. See Cookies and history below.
- **No downloads.** If a page tries, you see "Downloads are off in secure tabs."
- **Its own profile.** A secure tab uses a separate in-memory browser profile. Cookies, site data and caches never touch your disk (except through the sealed cookie jar below). Closing the last secure tab starts retirement of that session and its popups. Gormlin waits for the native profile's actual retirement before saying its data is gone or starting a replacement secure session.
- **Screen capture.** It depends on the platform.
  - Windows: the whole Gormlin window is excluded from screen capture while a secure tab is the one on stage. A secure page is shown only after Windows confirms the exclusion is on, including when you switch to it, restore or bring back the window, and for its popup windows. If Windows can't confirm it, the page area says "This secure page can't be protected from screen capture on this display, so it isn't shown" instead, a popup that can't be protected doesn't open, and the page's own dialogs wait with general wording until the page is protected. Until then the tab strip and address field show only "Secure tab", with no title, icon or address. The tab strip does the same for every secure tab while an ordinary tab is in front, because the window can be captured then; the titles come back when you switch to a secure tab. Closing a tab whose page isn't shown, or quitting, closes it without asking to leave, since you can't see the page's question. DevTools opens for a secure page as it does for any page; its window is protected the same way, and stays closed with the same sentence if it can't be.
  - Mac: Gormlin asks macOS to leave each secure page window out of capture, but macOS doesn't promise to honor that, so treat it as requested, not proven: a share or recording may still show the page. The page is shown either way. See [Sharing your screen on a Mac](#sharing-your-screen-on-a-mac).
  - Linux: there is no protection from screen capture. Secure tabs work there, but don't share or record your screen while one is open.

### Reach (which sites it may open)

The status line under the toolbar says what a secure tab may reach. The text is the host's own:

- "Reach: unrestricted (SSO not configured)": no sign-on is set up, so a secure tab opens any site.
- "Reach: signed in, 3 sites": you are signed in and these many sites are allowed. While you sign in again, it adds "signing in again".
- "Reach: sign-in pages only (signing in to SSO)": a sign-in is under way. Only the sign-in pages load until it finishes.
- "Reach: sign-in pages only (restoring your SSO sign-in)": Gormlin is restoring your saved sign-in. Only the sign-in pages load until it finishes.
- "Reach: sign-in pages only (SSO sign-in expired)": your sign-in ran out. Sign in again; only the sign-in pages load until you do.
- "Reach: sign-in pages only (signed out of SSO)": sign-on is set up but you are signed out. Only the sign-in pages load.
- "Reach: none (secure browsing settings are invalid)": fix them in Admin.

A site outside reach does not load; the tab shows a "Blocked in secure tab" page and a notice naming the site and why, for example "This site is not in your SSO reach." or "You are not signed in to SSO". Reach is checked on every navigation, so changing it in Admin takes effect with the next page you open, with no restart.

### Cookies and history

What a secure session remembers depends on whether SSO is configured, decided when the session starts (the first secure tab opens):

- **SSO configured (sealed):** persistent cookies are saved to a sealed, encrypted jar and restored next time, so you stay signed in to your sites. Pages you visit are not added to history. If the sealed jar cannot be opened (for example, the OS secret store is unavailable), cannot be read, or its cookies cannot be completely restored into the session, the status line says "Secure tab cookies are kept in memory only and end when the last secure tab closes" and why instead. A partial, oversized or timed-out restoration keeps that whole live session memory-only; late callbacks cannot silently enable jar writes. The old jar is left unchanged and nothing is written in plain text.
- **SSO not configured (incognito):** the status line says "Incognito: nothing from secure tabs is kept; cookies and site data end when the last secure tab closes (SSO not configured)." No history and no cookie jar.

The secure cookie save status describes the last completed snapshot, not a promise that live cookies have not changed since then. An incomplete, capped or failed export does not replace the older sealed jar. A failed save stays visible, with **Retry secure cookie save** while that exact session still accepts new saves. Final retirement fences new retries and joins the writes already admitted before releasing the session. Stay preserves periodic saving for a surviving sealed session. Final close still retires the in-memory profile after its best-effort save; if the newest cookies could not be saved, the status says so and the older jar remains available for the next session. Secure pages are never offered by Reopen closed tab.

Each secure session starts fresh for page permissions: ordinary saved **Allow and Block** choices neither seed the session nor act as a fallback. With no choice in that exact live session, the policy is **Ask**. **Allow once** still approves only the current request without remembering future approval. **Allow for this secure session** and **Block for this secure session** keep choices only in that session's memory, including across its tabs and **Stay**; app links use **Open for this secure session**. Actual session retirement clears its choices without clearing a newer session's choices. The next session starts at Ask again. Secure choices never change ordinary **Site permissions**, and this permission rule does not change the separate SSO cookie behavior above. The native completion and qualification limits in [Page permission prompts](#page-permission-prompts) still apply.

## Single sign-on (SSO)

SSO is how a secure tab knows who you are and so which sites you may reach. Gormlin supports OpenID Connect: Microsoft Entra ID, and a local Keycloak for testing. Setup is in [Admin](admin.md) under **Secure browsing**.

### Setting it up

1. In your identity provider, register Gormlin as an application. **Secure browsing** shows the exact values to enter, each with a **Copy** button: Platform, Redirect URI, the manifest key (for Entra), and the scopes requested. The redirect is a loopback address on your own computer; Gormlin picks a fresh port for each sign-in and the provider ignores the port.
2. Under **Identity provider**, enter the **Issuer** (for Entra, `https://login.microsoftonline.com/<tenant id>/v2.0`) and the **Client ID**, the application's ID.
3. Under **Reach**, press **Add role** and list the sites each role may open in a secure tab. A role is an app role's Value from the provider. Origins are `https://host` or `https://host:port`, one per line, with no path.
4. Press **Save secure browsing settings**. The next secure-tab navigation uses them.

A person reaches the sites of every role they hold. The identity provider's own sign-in pages are always reachable. With no roles, or none listing any site, a signed-in person reaches only the sign-in pages. Groups are not used; assign app roles.

### Signing in

Press **Sign in** in Admin. Gormlin opens the provider's sign-in page in a secure tab and switches you to the Browser; finish it there. It has no time limit; **Cancel sign-in** stops it. When it completes, Admin shows your name, username, roles, when the token expires (renewed automatically) and the sites you can reach.

The session stays alive in the background. Gormlin renews it before it expires, and across a restart it renews from a sealed copy of the refresh token. If renewal fails for good you are signed out and the status line changes. **Sign out** clears it and removes the sealed copy. Changing the issuer or client ID signs you out. However the sign-in ends, open secure tabs, their popups and DevTools go off screen at once and close without asking to leave, and their cookies and the sealed cookie jar are cleared. A plain page in each tab's place says you were signed out.

If your company's sign-on passes through another provider (ADFS, Okta, Ping), that provider's address is not an allowed sign-in page yet, so a signed-out secure tab blocks it. There is no setting for extra provider addresses.

## Agent control and "Take the wheel"

An agent can browse with these actions: navigate, new tab, back, forward, reload, stop, home, list, switch and close tabs, read the page (text or elements), read the accessibility tree, audit accessibility, measure contrast, click, type into a field, select an option, scroll, screenshot, and run a script. Page text an agent reads is treated as untrusted.

An agent can also send several of these at once, for example to fill in a form or a timesheet: clicks, typed fields, selected options, scrolls, page reads, tab changes and any other browser action, done in order. This is the `batch` action. After a step that goes to another page or tab, later steps can read there but not click or type. Each step follows the same rules as when the agent does it alone, so a step you set to **Ask first** still shows its card and one you deny is still refused. A rule on `browser.batch` covers the batch as a whole. A step waits up to 5 seconds for its field or button to appear. The batch stops at the first step that fails, when a new page loads, or when you use the browser yourself. What was already done stays done. The chat shows how far it got, for example "Did 7 of 9 steps on the page".

When an agent reads the page it sees form fields as they are now, the way you see them: what is typed in a text box or text area (not what the page first put there), the option chosen in a list and whether a checkbox or radio button is ticked. Some fields are never read, so what is in them is never sent to the agent's provider: passwords, hidden fields, file pickers, fields the page marks as card details, one-time codes or passwords, and fields the page shows as dots. The agent is told such a field exists and why it was not read.

After `type_into_selector`, Gormlin reports the readback separately from the typing action. A sensitive or unreadable field returns `readback_status: withheld` with a reason and no value. An ordinary empty field is reported as an observed empty value. If the readback is stale, unavailable or fails, its status explains that; it does not mean the authorized typing or submit was withheld.

Your toolbar always works. The address field, Back, Forward, Reload, Stop, Home, new tab, closing and switching tabs, find, zoom, the Browser keyboard shortcuts, the page menu's Open link in new tab, and the answers to page dialogs and permission prompts act the moment you use them, even while an agent is browsing. The agent's next browser action is then not done; it is told you used the browser and re-reads the page before it acts again. Typing and clicking inside the page itself is one party at a time. When an agent starts a browser action it takes ownership of the page and you see a banner under the toolbar, "Browser input ownership":

- "**name is browsing**" (for the main agent, "prime is browsing"), plus a line of progress such as what page it is reading.
- Other states read "Human controls input", "Input ownership changing" and "Browser input unavailable".
- "Earlier browser actions may still finish." appears when Gormlin could not confirm a final action's result.

The banner's buttons:

- **Take the wheel**: take input back now, without waiting for a settings write. Agents stop auto-driving the Browser for this run, so none grabs the wheel again until you press **Allow agent**.
- **Stop agent**: end the agent's current run. It is greyed out ("No agent is driving this browser") when nobody is driving.
- **Watch it work**: hand the wheel back to the agent whose action you took over, so it continues from where it was. It shows only while that is still possible.
- **Allow agent**: shown while you hold the wheel with agent driving switched off. It lets agents drive again.

Input ownership and the saved preference are shown separately. Take the wheel
and Stop agent revoke the agent's in-memory permission immediately and start
restoring physical input without waiting for a settings write. The banner keeps
showing input ownership changing until the host confirms that restoration, and
separately says when saving the off preference is pending or has failed. A
failed save is retried. If the app closes before the newest off value is saved,
the previously saved preference may be loaded on the next run.

**Take the wheel** and **Stop agent** are also in the Browser menu (the three-line button at the far right of the toolbar, under COMMAND). The menu has **Reopen closed tab**, **Pin this tab**, **Bookmarks**, **Site permissions** and **Stop loading** as well.

### What agents can reach

Agents never see secure tabs, as above. For other pages, the destinations an agent chooses (an address it navigates to or opens) go through its egress policy, set per agent in [Admin](admin.md) under Tools & Sandbox, Security, **Agent egress**:

- **Default: block only link-local, cloud-metadata and Gormlin's own ports**.
- **Also block loopback and private (LAN) addresses**.
- **Allow only the hosts listed**: an allowlist, **Allowed hosts, one per line**, each a bare host or `host:port`.

A refused address fails the action with the rule that stopped it. This applies to what an agent chooses, not to what you type.

The last two rules also follow the page while an agent is driving a tab, in Full mode too. They hold the invisible browsers of spawned agents and of `fetch_page` for as long as those are open. Gormlin checks each address before the request leaves:

- the page itself, every redirect on the way to it, and back, forward and reload;
- frames, images, scripts and other files the page loads, and redirects of those;
- popups, and everything the popup loads;
- requests made by the page's workers, including service workers.

The name of a site can lead to one address when it is checked and to another a moment later. So Gormlin also makes the connections itself while the agent drives a tab. For every site a request of the agent was allowed to reach, it looks the name up, checks the addresses against the agent's rules, and connects only to an address that passed. The agent's first request waits until this is in place. If that can't be shown within a few seconds, the agent's action fails with the reason, and nothing is sent.

If a refused page comes back from the browser's memory without a request, the agent can't use it. Gormlin asks for a blank page in its place, and the log says `browser blocked page replaced` once the blank page is there, or `browser blocked page not replaced` with the reason.

The agent is told which site was blocked and why, and the log has a `browser site blocked` line for each refused request. For refused connections to the same site there is a line at most every two seconds. If a page causes many refusals between two calls of the agent, it reads eight of them, always with the latest one that stopped a page from loading, and how many were left out.

Some connections are not requests, so they are handled separately:

| Connection | A tab you can see | An agent's invisible browser, or `fetch_page` |
| --- | --- | --- |
| WebRTC (calls, peer-to-peer data) | Blocked | Blocked |
| WebSocket | **Not checked**, but see below | Checked like any other address |
| WebTransport | Doesn't work while an agent drives | Blocked |
| Connections opened ahead of time | **Not checked**, but see below | None are opened |

In a tab you can see, a WebSocket or a connection opened ahead of time goes wherever the page wants, also to a site the agent's rules block. If it goes to a site and port that a request of the agent was allowed to reach, its address is checked like the others, and one that is already open to an address the rules refuse is closed.

- **WebRTC** can't be checked site by site, so a page under these rules doesn't get it. A page that was already open when the agent came may hold a WebRTC connection that can't be taken back. The agent can't act on such a page: it is told to load the page again, or to open the address in a new tab. While it is on its way to another page, the old one keeps running until the new one arrives. Your other tabs keep WebRTC. A page the agent leaves behind gets it back when you reload it or go somewhere else.
- An invisible browser under these rules makes all its connections through Gormlin, which checks the name and the address it connects to. It doesn't use a proxy set in your system. If you change an agent's rules, open connections the new rules refuse are closed. If you give an agent its first rule while its invisible browser is open, that browser is closed and the agent's next call opens a new one.
- Another open tab of the same site can still pass things on: a page can talk to it, and that tab isn't checked. Browser extensions aren't checked either.

The check ends when the agent's run ends, when you send that tab somewhere yourself, or when you choose **Take the wheel** or **Stop agent**.

Your other tabs can still open every site, also private addresses and sites the agent may not visit. While the agent drives, this is different for your ordinary tabs, or for your private ones if the agent's tab is private:

- Their new connections go through Gormlin too, without HTTP/3 and WebTransport. Pages use HTTP/2 or HTTP/1.1 instead. Both come back when the agent is done. Downloads and streams that are running then go on.
- The names of sites are looked up with your computer's own DNS settings, even where the browser would have used a secure DNS service.
- A site you and the agent both have open follows the agent's address check in your tab too. If its name leads to a private address that the agent's rules refuse, your tab can't load it until the agent is done.

**If your computer uses a proxy**, an agent with site rules can't use your tabs. The proxy looks up names and connects, so Gormlin can't check where a connection goes. The agent is told so, and the log says `proxy_configured`. Agents without site rules, and your own browsing, are not affected.

There is one more side effect: sites share one service worker between tabs, so if you have the same site open as the agent, that site's worker can't reach a blocked address until the agent is done. The log line then says `operator_tab_same_origin=true`. A worker that belongs to no site at all follows the driving agent's rules too.

## Sharing your screen on a Mac

On macOS each normal page lives in its own window, so a screen-share picker could otherwise offer many Gormlin windows. Gormlin mirrors the shown page into the main window instead. The picker lists one Gormlin window, and sharing it shows whatever you see: Chat or the page. The separate page windows are excluded from capture.

Secure pages are never mirrored. They keep their own window, and Gormlin asks macOS to leave it out of capture. macOS doesn't promise to honor that request, so a share may show the secure page or its area blank; don't rely on it. If Gormlin cannot mirror a page, that page's own window stays shareable.

## Site tools (WebMCP)

Some websites offer tools an agent can call. The toolbar shows **Site tools (N)** when the current page reports any; click it for **SITE TOOLS**: each tool's name, whether it is read or write, and its grant: "Asks first", "Always allowed", "Changed since allowed, asks first" or "Denied". The page's own claims about a tool ("site claim: read-only") are labelled as claims, because a site can misstate them. If the page cannot offer tools, the panel says why. **Forget** removes a stored decision, unless `gormlin.json` supplies it.

When an agent wants to run a site tool, **Allow this site tool to run?** appears. It shows the site, tool, tab and conversation, exactly what the agent will send, and what the site wrote about the tool. Nothing runs until you choose:

- **Allow once**.
- **Always allow on** that site (not offered for tools the site calls consequential, which ask every time).
- **Not now**, which refuses only this call and remembers nothing.
- **Deny**, which is remembered for that site and tool.

Escape answers **Not now**; clicking outside does not answer. While an answer is being sent, Escape does nothing. The question has no time limit: it waits until you answer it or the agent's call is stopped. If the call is stopped first, nothing is remembered. If a tool changed since you allowed it, the dialog says so and asks again. Site tools only run for an agent while agents are permitted to drive the Browser. Spawned agents and Jobs workers have an invisible browser of their own, where listing and calling site tools (`webmcp_list` and `webmcp_call`) is not available; they cannot use the tools of the page you have open.

If a page asks you to do something in the Browser itself, a banner "A site needs you in the Browser" appears with **Show browser** and **Decline**.

## Extensions

The puzzle-piece button opens **EXTENSIONS** for the browser profile. **Add from folder...** installs an unpacked extension. Each row has an **On** switch, **Options** when the extension has a page of them, and **Remove** (which asks "Remove ...?" first).

## Related pages

- [Chat](chat.md) for the agents you ask and the conversations that drive the Browser.
- [Admin](admin.md) for Secure browsing, Security and General settings.
- [Keyboard](keyboard.md) for every shortcut.
- [Troubleshooting](troubleshooting.md) if the Browser shows "Browser host unavailable".
