# Migration console

A change-request workflow for moving an app from one Toft install to
another — from the one your developers use to the one your customers use.

A developer opens a request to move one of their apps, attaches whatever the
change board needs to see, and submits it. A named reviewer reads the request,
looks at the attachments, and approves or rejects. An approval is followed —
straight away, or at a time somebody scheduled — by a push that either creates
the app on the target install or ships a new version of one that is already
there.

This is a Toft Gallery extension. An administrator installs it from the
Gallery on the **source** install, then completes a short setup.

## What it does

- **Requests pin a release, not an app.** The reviewer approves a specific
  build. If the app is deployed again before the migration runs, the console
  says so and still ships what was approved.
- **The submitter never picks the destination.** The first successful deploy
  binds a source app to a target app, and every later request follows that link.
- **The reviewer chooses the name and the audience.** What the app is called on
  the far side, and whether it is private, signed-in only, or public. The choice
  carries to the next migration of the same pair, and once a request is decided
  neither can be changed on it.
- **A security scan can come first.** With *Every request needs a security
  scan before review* on in Setup → Settings, a new request waits for the
  **scanning team** (Setup → Scanning team: people or groups, like the
  reviewers). They are emailed, attach the scan reports, and either mark it
  ready for review — at least one document must be attached, and their summary
  is shown to the reviewer — or fail the scan with a reason. A failed scan ends
  the request and emails the requester, and the fix is a newer release. Off by
  default.
- **The people a request is waiting on are told.** The scanning team when a
  request needs a scan, the reviewers when one is ready for review — a person at
  the address the console last saw for them, a group at the group's own
  address. Anyone on a roster the console has no address for is noted in the
  request's history.
- **Notes and documents in two places.** A standing note and standing documents
  on the app, which every request for it inherits; and a note and documents on
  each request, for that release.
- **A request has owners.** The requester is the first; any owner, or one of
  the console's editors, can add more — on an open request or a finished one —
  picked from the people who have used the console, with the app's own owners
  (its owner and its owning group's members) listed first. An owner can do what
  the requester can: follow it, change it while it's open, withdraw or cancel
  it, delete it, add owners, and raise the next request for the app; and gets
  the requester's emails.
- **Requests can be deleted.** An owner can delete a request that hasn't
  deployed; the console's editors can delete any request except one being sent
  right now. The request number is typed back to confirm. The request, its
  notes and documents go; the history keeps a record that it existed and who
  deleted it, and an app it deployed stays deployed. A request another one was
  promoted from can't be deleted until that promotion is.
- **An approved migration can be called off.** Until the push starts, a reviewer
  or one of the request's owners can cancel it, with a reason. *Cancelled* is a
  state of its own, not a wording: withdrawn is before anybody decided,
  rejected is a reviewer saying no, and cancelled is a change that was approved
  and then stopped. A year later those are three different answers.
- **Anything that did not go can be raised again in one click.** A failed,
  rejected, withdrawn or cancelled request offers a link that opens a new one
  with the app, the release, the target, the destination and the reason already
  filled in. It is a prefill and never a reopening: the new request gets its own
  review, because the old approval was for those bytes.
- **A newer version follows the same path.** A deployed request offers
  *Migrate a newer release*: a new request for the same app and target, with
  the release left to choose and the one already sent marked, never
  preselected. For a promotion it starts at the first target of the chain —
  a newer release reaches Prod by going through Stage again. The name on the
  target comes from the app already there.
- **Environments can be put in order.** A target can require another — Prod
  takes releases from Stage — and then a request to it must **promote** a
  request that deployed to Stage. The app and the release are copied from that
  request, and four things are checked when it is raised, approved and pushed:
  the Stage request deployed; it is the newest one for that app on Stage; Stage
  is still serving exactly that deployment (read live, so a Stage redeployed by
  hand stops the push and says what it serves now); and the last promotion of
  the app to Prod is not holding an unacknowledged build difference. Chains are
  longer the same way: QA → Stage → Prod. A target nothing requires behaves as
  before.
- **Prod gets the bytes Stage got.** A push to a target another requires keeps
  its zip in the console's database, and a promotion sends that zip — checked
  against its recorded sha256 — rather than downloading the release again, so a
  release the source has since pruned still ships.
- **The packages are checked from the platform's own SBOM.** When the Stage push
  succeeds the console stores Stage's SBOM for that deployment. A target can
  **require locked dependencies**: a promotion to it passes only if that SBOM
  says every ecosystem's lockfile was read, and otherwise waits for a reviewer
  who did not raise it to waive the check, with a reason. After a promotion
  deploys, **build parity** compares Prod's SBOM with Stage's — package versions
  and the interpreter — and a difference mails the administrators' group and
  holds the next promotion of that app until a reviewer acknowledges it.
- **Everything is recorded.** Every action — submitted, approved, rejected,
  scheduled, pushed, failed, attached, edited — is a row, and the record is
  readable per app: *what has ever shipped from this app, and where is it now*.
  A deployed request, Setup → Links and the app's page link to the app where it
  now runs, at the address the target itself says it serves apps from.
- **It can email.** The requester when their migration finishes, and an
  administrators' group when something fails. Both need an email connection
  attached to this app; without one, nothing about email appears at all.
- **Security scan results have a place.** SAST and DAST columns exist and
  nothing fills them yet. Toft's own dependency verdict is shown and recorded,
  because the platform already produces it — but Toft keeps one only for the
  release serving on the source, so a request for any other release says
  nothing was recorded rather than borrowing that one. The release picker also
  says when the source's dependency policy has locked the app, and when it
  refused a newer build, which is why that build is not on the list.

## Installing it

Install from the Gallery. The deploy dialog asks for two values:

| | |
|---|---|
| `DATABASE_URL` | A Postgres database for the console's own records. Use one you already back up — this is an audit record of production deploys, not a cache. |
| `TARGET_KEY_SECRET` | Any long passphrase. Each target's deploy key is encrypted with it before it is written to the database. |

Then four steps, each an ordinary administrator action:

1. **Turn on viewer identity** for this app, on the app's settings in Toft.
   Without it the console cannot tell who raised or approved anything.
2. **Set its visibility to signed-in viewers.** An extension lands private,
   which is its owner and this install's administrators; everybody who raises or
   reviews a migration has to be able to open it. Nothing becomes public — the
   platform still decides who is signed in, and this app still refuses anybody
   its own roster does not name.
3. **Add this install as the source.** Create a deploy key here with the
   **Read** scope and paste it in under Setup → Source and targets. Read-scoped on purpose:
   the credential the console holds on the install it runs on can pull a release
   and cannot deploy anything. It asks for no address: the console uses the
   one Toft gives this app for itself — usually loopback or a cluster-internal
   name, accepted as it is because Toft named it rather than somebody typing it.
4. **Add a target.** An administrator on the other install creates a
   **Deploy**-scope key there and gives it to you. No credential moves between
   installs on its own.
5. **Add a reviewer**, under Setup → Reviewers — or decide you don't need one.
6. **Add a scanning team**, under Setup → Scanning team, if requests must be
   scanned before review.

**Review is a setting.** *Requests need a reviewer's approval* is on in Setup →
Settings until an editor turns it off. Off, a request is approved the moment
it's submitted, in the requester's name, and sent straight away; the form asks
the requester for the owning group a reviewer would otherwise have chosen. A
request that still needs a person — a failing lockfile check to waive, or a
promotion that can't run yet — waits for a reviewer anyway, and its history
says why. Turning it off or on is recorded in the history. With scanning on,
review off still waits for the scan; marking it ready approves it.

**Trying it on one install.** A target may be this same install: under
Setup → Source and targets choose *This install, as a target* and paste a **Deploy**-scope
key created here, beside the read-scoped source. Neither asks for an address —
the console uses the one Toft gave it. A migration to it lands as a second
app named after the target — `orders` to a target labelled *Test* becomes
`orders-test` — because the source app already holds its own name. Everything
else behaves as it would between two installs.

There is no schedule to add. Migrations are processed by a job,
**`process-migrations`**, declared in this app's `toft.toml`: every five minutes
it starts approved migrations that are due, follows their builds on the target
and retests each target once a day. It arrives with the deploy and runs in a
process of its own, so this app may sleep between visits like any other.
Approving a migration to run now starts the job straight away. Its runs and a
pause until the next deploy are on the app's **Automation** tab, and the Setup
page has a *Process migrations now* button for the console's owners and
editors. The one thing that stops it is an administrator switching jobs off on
the install, and the Setup page says so when Toft refuses to start it.

A mail about a migration names the app, the install it came from, the target,
the release and the request, and links to the app on the target once it exists.

For **staged promotion**, edit the later target under Setup → Source and targets and choose
*Takes releases from* the earlier one. Locked dependencies and build parity
read each install's SBOM, and an install records a package list only with its
**dependency policy on, with scanning on deploy** — on both. With it off, the
lockfile check fails saying so, and parity reads *not recorded*, which holds
nothing. A Python app is *locked* when its `requirements.txt` pins and hashes
every package (`uv pip compile --generate-hashes`), which Toft then installs
with `--require-hashes`; any other Python app needs a waiver on a target that
requires locked dependencies. An R app built by two Toft versions differs on
the platform's own rows (renv, the SDK), and parity reports them for a reviewer
to acknowledge rather than hiding them. A
target that another requires cannot be removed until that is cleared.

Optionally, choose a **time zone** under Setup → Settings. Every time the console shows —
pages, history, release labels and mail — is written in it, and a migration's
scheduled time is entered in it. Unset, times are on the install's clock (UTC)
and a schedule is read in the reviewer's browser time zone.

Optionally, **attach an email connection** to this app if you want
notifications.

Optionally, **turn on the assistant**. A Toft administrator attaches a model
connection (Bedrock or OpenRouter) to this app; then one of the console's
editors ticks *Offer the assistant* under Setup → Settings and picks which of the offered
models it uses. People get an **Assistant** tab where they ask about their
migrations — *what's waiting on me?*, *why did request 42 fail?* — or describe
one — *send the new version of orders to Prod* — and it prepares the ordinary
request form, filled in, for them to check and submit. It reads with the person's own access, the same rules the pages
use, and it cannot submit, approve, reject or cancel anything: the form's own
submit does that, with every check it always makes. Its model calls go through
Toft's model gateway, so they are charged to this app and stop when the
connection is detached. The conversation is not saved. Without a model
connection the setting is not shown at all.

**Setup**, inside the app, lists all of this and shows what is still
outstanding; its tabs hold Targets, Reviewers, Scanning team, Links and Settings. Everybody
else sees two things: **Requests**, and the **Assistant** when it is on. The
forms show what most requests need — app, release, target, reason; approve or
reject — and fold the rest (the name and visibility on the target, a schedule,
notes, documents, people) behind one line each.

## What it does not do

- It does not prove Prod runs the same files as Stage. Parity compares the
  package **versions** each install's SBOM records; the SBOM carries no hashes,
  and the operating system and runner image beneath the interpreter are outside
  it. It does not roll Prod back on a difference either — it holds the next
  promotion.
- It does not promote anything but the newest release on the upstream target.
- It does not avoid a rebuild. Toft exports source and imports source, so
  the target builds what it receives.
- It does not overwrite a value set on the target. Environment variables are
  synced on every migration: a variable added on the source is added on the
  target, with its value unless it is sensitive; one deleted on the source is
  deleted there; one empty on the target is filled in. A value somebody set on
  the target stays, and a variable added only on the target is left alone.
  Sensitive values can't be read by anyone, so they arrive empty for somebody
  on the target to set. The request's history says what each sync changed.
- It does not carry storage or connections. The app arrives on
  the target with no storage mapped and no connection attached, and
  the key it pushes with cannot add any of them — the target's administrator
  does, once, as with sensitive values. Jobs declared in the
  app's `toft.toml` do arrive, because they are part of the code.
- It does not run a security scanner. The scanning team runs theirs and
  attaches the reports.
- The assistant does not act. It answers and prepares a form; a person submits
  it, and a reviewer decides it, exactly as without it.
- It does not have a multi-step approval chain. One approval, by one reviewer
  who did not raise the request — or none, if review is turned off.
- It does not retry. A push that failed is not re-run and a cancelled request is
  not restarted — both offer to raise the same request again, which goes back
  through review.
- It does not watch a build for ever. A push whose deployment disappears on the
  target, or about which the target has said nothing for six hours, is marked
  failed with that reason, so no request stays *deploying* with nobody able to
  move it.
- It does not recall a push that has started. Once the release is on the target,
  what happens next is decided on that install.
- It cannot list your users. The key it holds may read group names, counts and
  addresses and never who is in a group, so where it asks for a person it
  offers the people it already has a name for — anyone who has opened the
  console, or raised, decided or been named on a request here — and accepts any
  Toft user id. Adding a reviewer offers this install's groups the same way.

## Things worth knowing

**The console's database holds release zips.** A push to a target that another
target requires keeps its zip (up to the 110 MB archive ceiling) with that
target's SBOM, until no promotion could use it: one per app per required
target, plus any a request in flight still reads. A console with no required
target stores none.

**The console holds keys for your estate.** Each target's key can deploy to any
app on that install. If the console is compromised, so are those keys. The
controls that exist are real — a deploy key cannot delete an app, change who may
do what, or read a credential, and any of them can be revoked from that
install's admin page in one click — but "the console only deploys what was
approved" is app code, not a boundary.

**Documents are stored in the database and served back carefully.** A PDF
renders in the page; everything else downloads. The console decides how to serve
a file from its own short list and never from what the uploader called it.

**Two people are never the same person.** A reviewer cannot approve their own
request. The one exception is the optional per-target "send newest" button on an
established link, which needs a reason and is flagged in the record. That button
lives on the Links page, which is why the page admits a reviewer as well as an
editor: the roster is deliberately not the administrators, so a page only
editors could open would hide the control from everyone entitled to press it.
Deleting a link is still an editor's.

**The name the reviewer chose is the name the app gets, or the push fails.**
A first migration creates the app with its slug stated exactly, so a slug
already taken on the target fails the push with the target's own words
(`name_taken`) rather than landing the app on `<slug>-2`. Pick another on the
request and raise it again. Slugs are cut to 54 characters, the platform's
ceiling.

**The app name and the slug are both chosen.** The request form shows the
app's display name and its slug on the target, filled in with what they will
be: what the app is called there already, else its name and slug here. Either
can be changed when raising, while it awaits review, or at approval, and a
later request that changes them renames the app there. Renaming the display
name on a later request needs a target running Toft 0.10 with name-on-push;
an older one keeps the name it has.

**A first migration to a target needs a group on that target.** A deploy key
belongs to nobody, so an app the console creates has to be owned by a group over
there — and the approval screen reads that install's group directory and offers
it as a list, refusing a group that has nobody in it. A brand-new Toft is
on the demo tier and the demo tier locks Groups, so a fresh target has none at
all; the console says so at the approval rather than letting it arrive as a push
failure on the far side several minutes later.

**A target can fix the group that owns what the console creates there.** Set
*Apps created on … are owned by* on the target — Stage's group on Stage, the
production group on Prod — and every app the console creates on that install is
owned by it, whoever approves; the reviewer is not asked. Leave it blank and the
reviewer chooses per app. Later migrations ship new versions of an
app and never change its owner.

## Building it

```bash
go build ./...
go test ./...
```

Go, standard library plus `pgx`. No Node, no bundler, no CDN: the pages are Go
templates and the interactions are htmx, which is vendored into the repository
and served from the app's own path. Every dependency must be pure Go — Toft
builds Go apps in an image with no C compiler, and a package that needs one
fails with an error that does not explain itself.

The stylesheet copies Toft's tokens rather than importing them, because a Go
app cannot import a React component or a Tailwind build. Every value in it was
read out of the running product rather than picked off a palette, and the two
typefaces — Geist and Geist Mono, the same faces the platform ships — are served
from this app's own `/static` so an install with no egress renders the way every
other install does. When Toft retunes a token, this app does not find out;
that is the known cost of the extension shape, and it is why the file says where
each number came from.
