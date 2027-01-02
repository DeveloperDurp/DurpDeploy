# Design system

DurpDeploy is a compact operations console. Reuse DaisyUI semantic surfaces,
readable tables, and visible status labels in both `mocha` and `light` themes.
Theme definitions and Tailwind scanning live in `static/css/input.css`.

## Tokens and layout

| Purpose | Classes |
| --- | --- |
| Page / raised / contrast surface | `bg-base-100` / `bg-base-200` / `bg-base-300` |
| Dividers | `border-base-300` |
| Primary / secondary / destructive action | `btn-primary` / `btn-secondary` / `btn-error` |
| Success / warning / error | Semantic `badge-*` and `alert-*` classes |
| Page / card title | `text-3xl font-bold` / `card-title` or `text-xl font-bold` |
| Supporting text / metadata | `text-sm` / `text-xs` |
| Commands, checksums, credentials | `font-mono` |

Use the default system sans-serif and 4px spacing scale. Reuse `gap-2`, `gap-4`,
`p-4`, `mb-4`, and `space-y-6`. Use semantic colors, borders, and shadows.
The main shell is `w-full px-4 sm:px-6 lg:px-8`, without a centered maximum width.
The document owns scrolling except inside native dialogs.

`page-header` places actions beside the title on desktop and below it on phones.
Keep Save and Back together. Controls use full touch sizes on phones and compact
desktop variants. Long names and action groups wrap with `flex flex-wrap gap-2`.
Never let a title push Back outside the viewport. Navigation changes at `xl`.

## Resource lists and tables

Projects, Deployments, Environments, Lifecycles, and Templates use full-width
cards at every size. Each card has one native positioned anchor, a plain bold
heading, a chevron, and visible hover/focus treatment. Do not nest controls.
Wrap all values; metadata uses one, two, or four columns by screen size.
Keep environment/version pairs together and retain status colors and labels.

Home deployments use labelled cards below `md` and zebra tables above it,
with one DOM and one link per entry. Other data tables use
`table table-zebra table-fixed w-full`, percentage column widths, truncated text,
and non-wrapping timestamps/actions. See [AGENTS.md](AGENTS.md#ui-design--table-layout-conventions)
for column patterns. Flex action groups belong inside cells.

Deployment filters start collapsed below `md`. The toggle shows an Active badge;
closing it retains values. Desktop filters stay visible. Load more appends the
same cards. Project history (`/projects/{id}/deployments`) shows deployments and
runbook executions together with a **Type** filter and compact/expanded toggle.
Releases list Version, Created At, and Actions; environment selectors and
Deploy/Force belong on the project Deploy page.

## Forms and dialogs

Use labelled native controls and existing form wrappers. Validation uses
`text-error text-sm` and semantic alerts. Shared CSS provides wrappers, label
colors, full-width fields, and 48px default controls. Hide initial Alpine forms
with `x-cloak`; keep directive expressions short and methods in the shared bundle.

Create Project and Lifecycle in native dialogs.
Create and edit Environment, Template, and Step in native dialogs.
Keep Save and Back/Cancel in a sticky header. Validation retains submitted values
inside the dialog. Success refreshes the relevant list/detail and closes it.
Cancel, Back, Escape, and backdrop clicks discard drafts and restore focus.
Preserve standalone URLs and native form submissions. Deployments use their pages.

Open the standalone project editor from **More ▾ → Edit Project** in the project
sub-navigation. Organize **Project Details**, **Git**, **Members** (including
Assigned Access Groups and Effective Access), and **Danger Zone** in collapsible
sections. Save returns to the project overview and shows a confirmation.

Lifecycle cards open the full workspace page. Keep promotion stages, shared
variables for global administrators, and lifecycle settings together.
Back returns to the list. Save and Delete return there after they persist changes.
Keep Delete last and preserve read-only viewer pages.

Lifecycle variable edits apply to each new deployment or runbook execution,
including existing releases. Project values remain release and runbook snapshots.
Queued and active executions keep captured values.
Explain this boundary in the editor and release page.

Delete is the final edit section, after settings and members, with confirmation.
No Delete control appears on creation forms or viewer pages. Step deletion returns
focus to another Edit button or Add Step. The fullscreen script editor has no
outside backdrop area. Dialog headings use `aria-labelledby`; repeated editor
headings use unique Alpine IDs. Coarse-pointer devices initially focus a header
control rather than opening the keyboard. Preserve desktop keyboard navigation.

Runbook version editors use compact step summaries and the same Add/Edit modal.
Save/Cancel stay in the header and Remove at the bottom. Stable editor IDs survive
reordering. The page action is **Create new version**; Back remains last.
Schedules reserve timestamp/action space and let the Schedule column expand.

## Navigation and motion

Navbar menus use native `details.dropdown.dropdown-end`, a focusable summary,
and `ul.dropdown-content.menu`. Active links use `menu-active`.
Internal navigation uses HTMX to replace main content, update navbar/title, and
push the existing URL. Focus moves to the main landmark. History restoration
fetches fresh content without storing protected markup in browser storage.
Forms, downloads, login/logout, external links, and modified clicks stay native.
Deployment forms use HTMX to show validation errors as toasts and retain form values.
Successful deployment submissions open the created deployment and update the URL.
Removed Alpine components release streams and observers.

Back uses native history with the existing parent URL as a direct-entry fallback.
Replace direct entries to avoid loops; keep anchors functional without JavaScript.
Use Navigation API position when available, otherwise favor real browser history.
Breadcrumbs, named destinations, and Cancel retain explicit destinations.

The project header shows **Deploy…** (plus an optional release picker and
**Deploy to `<env>`** promotion action when eligible) to users with deploy access.
Below the header, a persistent horizontal project sub-navigation bar
(`ProjectSubNav`) shows primary tabs (`Overview`, `Releases`, `Rollouts`,
`Steps`, `Variables`, `Deployments`) and places secondary project pages
(`Runbooks`, `Schedules`, `Deployment windows`, `Credentials`, `Notifications`,
`Packages`, `ArgoCD`, `Save as Template`, `Edit Project`) under **More ▾**.
When an item inside **More ▾** is active, it promotes into the visible tab strip.
Authenticated users select their theme (`mocha` or `light`) and overview density
(`Relaxed` pipeline stepper or `Compact` status strips) on `/settings/profile`;
the navbar theme toggle renders only for unauthenticated visitors.
Links use existing HTMX navigation. Reduced-motion preferences disable motion.
Avoid new motion or JavaScript packages.

## Home dashboard and Statistics

The home dashboard (`/`) focuses on active work and refreshes every five seconds
through one HTMX fragment. It shows **Needs attention** (pending approvals,
artifact gates, waiting windows, failed or unconfirmed items) and **Running**
executions, or an **All clear** mascot card when nothing requires action. Home
has no create controls; Projects and Environments provide them.

Operational metrics live on `/statistics` (linked from the top navbar).
Summary counts use three cards (`Projects`, `Environments`, `Deployments today (UTC)`)
in `grid-cols-2 lg:grid-cols-3`. Chart.js cards sit below summaries, one column on
phones and two at `lg`. Use fixed-height responsive canvases, semantic colors,
visible status labels, exact totals, and screen-reader daily counts. Load the
chart bundle only with data. Refresh chart data every 30 seconds. Stop the chart
timer and destroy chart instances and theme observers on removal. Avoid
animation/redraw for unchanged activity. Native view transitions animate
deployment sections for 200ms; keep header/charts outside them and respect
reduced motion and unsupported browsers.

## Deployment and agent surfaces

Deployment details stack metadata, actions, and live step logs on phones.
Keep verification below logs; disabled verification is a compact text line.
Show scripts on project/release pages rather than duplicating them in execution
logs. **Rollback** renders directly in `#deployment-actions`, and **Export all
logs** sits in log history navigation; one polling fragment updates actions
without moving Back. Rollback confirms explicit source/target/environment/gates.
Viewers see results and queue state without write controls.

Each release step has one native `details` log disclosure in release order.
Running, waiting, and failed steps open automatically. A polite status line names
the active step even when quiet. Show unattributed history as deployment messages.
Render terminal colors/bold as escaped spans, including plain plan diff markers.
`.deployment-log-box` uses dedicated light-theme surface (`#f8fafc`), border,
text (`#1e293b`), and semantic color overrides for readable contrast in both
`mocha` and `light` themes.

Log views use the captured startup row and byte budgets, with defaults of 2,000
entries and 4 MiB of previews, and lazy-load per step through
`/deployments/{id}/logs/page?step_index=...` with per-step **Older logs**.
Shorten oversized lines to 16 KiB at UTF-8 boundaries and show an explicit truncation marker.
Use **Older logs** and **Latest logs** for history navigation.
Pause live updates on older pages. Keep complete output available through **Export all logs**.
Keep step states visible when their output leaves the display window.

Use native Server container / Agent and Host / Container selects. Show only
applicable fields; require images for container paths and retain variable controls.
Agent containers require `agent/3` and a ready Docker/Podman runtime.
Show administrative state separately from heartbeat health, with labelled badges.
Drain is secondary, Resume positive, and Revoke/Delete destructive with confirmation.
When unresolved work blocks Delete, explain immediate access removal via Revoke.
Queued unclaimed work shows **Waiting for agents**, with polite live status.

## Packages and artifact review

Show one active package source without a repository selector. Enable only relevant
credential fields and use `x-cloak`. Version tests use a polite HTMX result region,
disabled submit during requests, and semantic alerts. Saving affects future snapshots.

Keep network/artifact settings in existing editor modals. Review cards show counts,
checksum, revision, expiry, and approver. Long values wrap. Native forms approve
or reject the exact revision/checksum. Preserve permissions: viewers get counts,
without write/download controls; writers can load redacted resource details.
Preserve an open disclosure during polling. Mask sensitive values and label unknown
values as known after apply. Keep producer-trust warnings visible.

Terraform additions/removals/modifications use success/error/warning colors,
action text, and signs. Before/After monospace blocks stack on phones and retain
red/green borders. Awaiting gates use warning, approved success, expired/rejected
error; status must remain understandable without color.

## Permissions and accessibility

Apply [viewer guards](AGENTS.md#viewer-role--ui-gating-pattern) to every write
control and form, including routes already gated by project/admin middleware.
Viewer lifecycle cards open read-only workspaces; template cards open History.
Retain native keyboard interaction, visible focus, labelled fields, live result
regions, reduced motion, and focus restoration after dialog dismissal.

## Historical UI follow-up

Re-check audit-detail spacing, long navbar names, template action overflow, and
lifecycle navigation during visual audits. These were historical feedback items;
the current resource-card and modal rules above remain the design contract.
