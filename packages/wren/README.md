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

- **Embedded, a change of user goes unnoticed.** If someone else signs in to
  the console in another tab, an open LIR tab keeps showing the first user's
  screens until it is reloaded. Its next change runs, and is audited, as the
  new user. The API applies the new user's rights to every request, but the
  new user can read what the tab already loaded for the first one, possibly for
  organizations outside their own scope, and can decide a request on the first
  user's screen. **Do not use embedded mode before this is built:** ask
  `/auth/me` when the tab becomes visible, when the window gets focus and after
  a console refresh, hold changes back until it answers, and reload if the user
  differs. The console SDK (rev `281ab8c`) cannot help: it names the user only
  once, when the frame connects, and its later messages, `SessionRefreshed`
  included, do not. Standalone, the app notices the change and reloads.
- **1 MiB per request.** nginx refuses more when embedded, and wren says that
  the text is too long.
- **Lists show the first 200 rows** (500 for pools and organizations) and say
  when there are more. There is no paging yet.
