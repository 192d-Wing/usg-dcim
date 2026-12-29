# wren

The LIR web app: request address space, decide requests, and manage pools,
allocations and ARIN registrations. Rust compiled to WASM with Yew, served by
nginx. It uses the LIR API under `/api/v1/lir/`, and otter-go for sign-in,
organizations and the IPAM lookups.

One build serves two modes:

- **Standalone** at `/lir/`, with finch's sign-in.
- **Embedded** at `/t/lir/`, in a frame of usg-ops-console, which vouches for
  the user.

## Build and check

Run these in this directory. `rust-toolchain.toml` names the toolchain.

```sh
cargo fmt --check
cargo clippy --locked --all-targets -- -D warnings
cargo clippy --locked --all-targets --target wasm32-unknown-unknown -- -D warnings
cargo test --locked
tools/build.sh                  # the release build, in dist/
```

The browser suite drives the release build in both modes, against a stub API
and a stub console. It includes axe checks of every screen.

```sh
export PLAYWRIGHT_BROWSERS_PATH="$PWD/target/playwright"
npm ci --ignore-scripts --prefix tests/browser
tests/browser/node_modules/.bin/playwright install chromium
tests/browser/run.sh            # or: run.sh "part of a check's name"
```

Without a private `PLAYWRIGHT_BROWSERS_PATH`, `playwright install` can delete
browsers that other projects on the same machine use.

`tests/browser/real.mjs` runs the same tasks against the real services and a
disposable database. Its first lines say how.

## Known limits

- **Embedded, a change of user is noticed a moment late.** The console does
  not tell the app when someone else signs in, so the app asks `/auth/me`: when
  the tab is shown again, when the window gets focus, after a console refresh,
  and before every change, which is one small extra request each. If the user
  differs, it hides the screen and loads again, and what was typed is lost.
  Until one of these happens the screen stays as it was. A change is held back
  until the answer is in, and not sent if there is none; a user who changes
  between that answer and the change itself is not noticed.
- **1 MiB per request.** nginx refuses more when embedded, and wren says that
  the text is too long.
- **Lists have pages of 200 rows.** Each page is loaded when it is opened, so
  rows can move to another page while others add or decide requests; nothing is
  lost, and Refresh shows the current state. "Oldest" on Approvals opens the
  last page. Lists cannot be filtered or sorted yet.
- **Choices show the first 500 pools and organizations and the first 200
  fabrics and VRFs,** and say when there are more. So does the list of pools.
- **The search for a source block shows the first 20 matches** and says when
  there are more. It needs `ipam:supernets:read` and covers the fabrics that
  the user can read. A block can also be added by its supernet id.
