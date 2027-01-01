# Connect AI apps with OAuth sign-in

AI apps that support remote MCP connectors (Claude, ChatGPT, Codex, Gemini
CLI, VS Code, Cursor) can connect to Vornik by signing in through the
browser. Nobody copies a key into the app: the person approves the
connection on a Vornik page, and the app receives tokens that expire
(within the hour, by default) and refresh themselves. Each connection can be revoked on its own.

## What you need

- A Vornik reachable at a public `https` address. A managed instance has
  one; on your own host, put Vornik behind a TLS proxy (see
  `deployments/podman/README.md`, "HTTPS with the quickstart").
- Version 2026.12.3 or later.

## Turn it on

On the setup page (`/ui/setup`), open **Connect AI apps**, enter the public
address and choose what an app may do. Vornik restarts itself once, about 30
seconds, and shows the address to give the app. By default an app can search
the project's memory and save notes to it; letting it start work is a separate
choice and needs a spending limit. (From version 2027.1.0.)

Or set it in `config.yaml`, which also covers several projects and other apps:

```yaml
companion:
  oauth:
    enabled: true
    public_url: https://vornik.example.com   # the address apps reach
```

On Enterprise, people sign in with their console account, and each gets a
companion key the first time they connect an app. Say what that key may
do; until `member_default` is set, every sign-in is refused:

```yaml
companion:
  oauth:
    member_default:
      project: my-project        # people must be members of it
      workflows: [companion-research-gather]
      budget_usd: 10
      memory_read: true
      memory_write: true
```

To let people connect an app to a project of their own, list it under
`member_projects`, each entry shaped like `member_default`:

```yaml
companion:
  oauth:
    member_projects:
      - project: family-assistant   # only its members are offered it
        memory_read: true
        memory_write: true
        budget_usd: 5
        tools: [recall, remember]   # optional: offer only these
```

An entry with no `workflows` makes a memory-only key: it cannot start
tasks, and the app is not offered the task tools. List the workflows
the app may run (`workflows: [research]`) when it should. `tools`
narrows what the app is offered to the listed tools; each must be one
the key may call.

The approval page offers `member_default` first, then each listed project
the person belongs to, and the app's key is made in the project they pick.
`member_default` stays required. Approving gives the app that project's
memory and budget, so list a project only with the rights you mean to
grant.

Restart the daemon. The connector address apps ask for is the public URL
followed by `/api/v1/mcp/companion`, for example
`https://vornik.example.com/api/v1/mcp/companion`. An app added with the
bare address (`https://vornik.example.com`) also works: an app that has
signed in is served the same endpoint there. Before 2026.12.6 it signed in
and then got `403` on every request; on an older install, add it again with
the full address.

## Which apps work, and what each needs

Every app below signs in against Vornik in an automated test on every
build. Other apps that sign in to MCP servers with OAuth may work, but
only these are tested. "Basis" says where the test's description of the
app comes from. **documented**: every behaviour the test relies on is in
the vendor's documentation. **reported**: at least one behaviour comes
from users (issue trackers, forums) and can change without notice.

<!-- connector-table:start -->
| App | Registers by | Settings needed | Basis |
|---|---|---|---|
| Claude | dynamic registration | none | documented |
| ChatGPT | metadata document | none | documented |
| Codex CLI | metadata document | `allow_loopback_redirects: true` | documented |
| Gemini CLI | dynamic registration | `allow_loopback_redirects: true` | reported |
| VS Code | metadata document | `allow_loopback_redirects: true` | reported |
| Cursor | dynamic registration | `allow_loopback_redirects: true`; `redirect_presets: [cursor]` | reported |
| Home Assistant | registered by hand | `redirect_presets: [home-assistant]` | reported |
<!-- connector-table:end -->

What the settings mean:

- **`allow_loopback_redirects: true`** lets apps that run the sign-in on
  the person's own machine return to `http://127.0.0.1`, `http://[::1]` or
  `http://localhost` on any port. It is off by default. The proof-key
  check (PKCE) stays required, so a stolen sign-in code cannot be used
  without the one-time code verifier that only the signing-in app holds.
- **`redirect_presets`** adds a named app's return addresses on top of
  the defaults, so you list nothing by hand. Two presets exist: `cursor`
  adds `cursor://anysphere.cursor-mcp/oauth/callback`, and `home-assistant`
  adds `https://my.home-assistant.io/redirect/oauth`. Turn a preset on only
  for an app you use. Each carries its own risk. Cursor's `cursor://`
  address can be claimed by another app on the person's machine. Home
  Assistant's address is a page on a host the Home Assistant project runs,
  not on the person's machine: turning it on trusts that host to pass the
  sign-in code only to the person's own Home Assistant. Either way, the
  person still approves each sign-in on the consent page, and the
  proof-key check (PKCE) stays required.

```yaml
companion:
  oauth:
    enabled: true
    public_url: https://vornik.example.com
    allow_loopback_redirects: true
    redirect_presets: [cursor]
```

- **`allowed_redirect_uris`** is the list of other return addresses an app
  may use. Left empty, it holds Claude's and ChatGPT's callbacks. Setting
  it **replaces** that list, so keep those three addresses when you add
  your own (presets are added on top either way).
- **Metadata documents** (`client_metadata_documents`, on unless set to
  `false`) let an app identify itself by the `https` address of a document
  describing it, instead of registering first. Only the document's return
  addresses that your settings allow are accepted. Turned off, apps that
  register this way are refused.

## Connect an app

1. In the app, add a custom connector (the name varies: "Add custom
   connector" in Claude, "Connectors" in ChatGPT, an MCP server entry in
   the CLIs and editors) with the connector address above.
2. The app opens a Vornik page in the browser. Sign in: with your console
   account (Enterprise), or by pasting a companion key (Community; create
   one with `vornikctl companion grant`).
3. Read what the app asks for, choose the repository scope its memory
   calls default to, and approve.

**Home Assistant** registers no client itself, so register one once and
give Home Assistant its id:

```bash
curl -fsS -X POST https://vornik.example.com/oauth/register \
  -H 'Content-Type: application/json' \
  -d '{"client_name":"Home Assistant","redirect_uris":["https://my.home-assistant.io/redirect/oauth"],"token_endpoint_auth_method":"none"}'
```

The answer holds a `client_id`. In Home Assistant, add it under
Application Credentials with any text as the secret: Vornik's clients have
no secret, so its token endpoint ignores one sent in the form. What proves
the sign-in is the proof-key check (PKCE), which Vornik requires; a sign-in
without it is refused. Then add the MCP integration with the connector
address and sign in as in step 2.

The app now lists Vornik's tools. Its access ends at the first of: you
revoke it; it goes 30 days without refreshing; 90 days pass since you
approved it. Then connect it again.

## Machines without a browser app

`vornikctl companion login` signs a machine in the same way. It prints an
address and a short code; open the address on any device, enter the code,
and approve. The bridge Claude Desktop uses (`vornikctl companion
mcp-bridge`) then works without a key, and `vornikctl companion token`
prints a current token for scripts.

## Revoke an app

In the console, your account page lists the apps connected with your
sign-in; revoke one there. A project's keys page lists every app connected
to that project, for its administrators.

## When sign-in fails

Start with `vornikctl doctor feature mcp-oauth`. From the Vornik host it
fetches what an app fetches before signing in (the two discovery
documents and the sign-in challenge) at your public address, and checks
the certificate's remaining life. Each failure names the step and the
fix. When your public address resolves to a private one from the Vornik
host (split DNS, a proxy on the same network), it says "not examined"
and lists the requests to run from outside.

| What you see | Why | Fix |
|---|---|---|
| The app says the server needs no sign-in, or cannot find it | `companion.oauth` is off, or `public_url` differs from the address the app uses | turn it on; set `public_url` to the exact address |
| "This app is not registered with Vornik" | the app registers by metadata document and those are turned off | remove `client_metadata_documents: false` |
| The app reports `invalid_redirect_uri`, or the page says the app "asked to return to an address it did not register" | the app uses a loopback or private-use return address your settings do not allow | add the setting from the table |
| The app connects, then fails after about an hour | the app does not refresh tokens | reconnect; report it to the app's vendor |
| The app worked for months, then asks to sign in | a sign-in lasts at most 90 days | connect it again |
| "Connecting apps is not set up on this Vornik yet" (Enterprise) | `member_default` is not set | set `member_default` (see Turn it on) |
| "You are not a member of this project, so you cannot connect an app to it." (Enterprise) | you are not a member of `member_default`'s project | ask an administrator to add you to the project |

## What this does not cover

- The table describes each app as tested on 2026-12-06. At each release a
  person signs in from the tested apps; between releases the automated
  test only replays recorded steps, so it still passes after an app
  changes. For 2027.1.0, on 2026-12-31, that was Claude and ChatGPT, and
  both signed in. Claude registered with a metadata document this time;
  Vornik accepts both ways.
- Vornik also speaks the stateless MCP revision 2026-07-28, on the same
  address, and an automated test signs in with a 2026-07-28 client; none
  of the apps in the table uses that revision yet.
