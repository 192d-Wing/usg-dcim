//! The two ways to reach the API. Which one is used depends only on the mount
//! point; neither can turn into the other.

use crate::api::client::{Method, NoAnswer, Renewal, Reply, Request, Transport};
use crate::base::Base;
use console_sdk::hooks::request_session_refresh;
use console_sdk::{ShellToTool, transport};
use futures::channel::oneshot;
use futures::future::{Either, select};
use serde_json::Value;
use std::cell::{Cell, RefCell};
use std::pin::pin;
use std::rc::Rc;
use std::time::Duration;
use wasm_bindgen::{JsCast, JsValue};
use wasm_bindgen_futures::JsFuture;
use web_sys::{RequestCache, RequestCredentials, RequestInit, Response};
use yew::Callback;
use yew::platform::time::sleep;

/// finch's storage keys. finch signs in and out; this app only reads the
/// token and stores a refreshed one, as finch does.
const TOKEN_KEY: &str = "dcim.token";
const ID_TOKEN_KEY: &str = "dcim.id_token";

const REFRESH: &str = "/api/v1/auth/refresh";
/// How long the console gets to answer a refresh request.
const CONSOLE_REFRESH_WAIT: Duration = Duration::from_secs(5);

pub enum Browser {
    /// finch's bearer token, on the shared origin.
    Standalone,
    /// The console gateway signs every request. The number counts refreshes.
    /// This variant never reads browser storage.
    Embedded(Cell<u32>),
}

impl Browser {
    pub fn new(base: Base) -> Self {
        match base {
            Base::Standalone => Self::Standalone,
            Base::Embedded => Self::Embedded(Cell::new(0)),
        }
    }

    fn base(&self) -> Base {
        match self {
            Self::Standalone => Base::Standalone,
            Self::Embedded(_) => Base::Embedded,
        }
    }
}

impl Transport for Browser {
    fn credential(&self) -> Option<String> {
        match self {
            Self::Standalone => stored(TOKEN_KEY),
            Self::Embedded(refreshes) => Some(refreshes.get().to_string()),
        }
    }

    fn expired(&self) -> bool {
        match self {
            Self::Standalone => stored(TOKEN_KEY)
                .and_then(|token| expiry(&token))
                .is_some_and(|at| at <= js_sys::Date::now() / 1000.0),
            Self::Embedded(_) => false,
        }
    }

    /// Standalone, a change of user shows in the shared storage.
    fn user_can_change(&self) -> bool {
        matches!(self, Self::Embedded(_))
    }

    async fn send(&self, credential: &str, request: &Request) -> Result<Reply, NoAnswer> {
        let init = RequestInit::new();
        init.set_method(request.method.as_str());
        init.set_credentials(RequestCredentials::SameOrigin);
        // Whatever a gateway in between allows: an old answer to "who is
        // signed in" would let a write go out for someone else.
        init.set_cache(RequestCache::NoStore);
        if let Some(body) = &request.body {
            init.set_body(&JsValue::from_str(body));
        }
        let url = self.base().api(&request.path);
        let prepared = web_sys::Request::new_with_str_and_init(&url, &init).and_then(|r| {
            let headers = r.headers();
            headers.set("Accept", "application/json")?;
            if request.body.is_some() {
                headers.set("Content-Type", "application/json")?;
            }
            match self {
                Self::Standalone => {
                    headers.set("Authorization", &format!("Bearer {credential}"))?;
                }
                Self::Embedded(_) => {
                    // otter-go refuses console writes without this header.
                    if request.method.is_write() {
                        headers.set("X-DCIM-CSRF", "1")?;
                    }
                    // Not console_fetch: it asks the console for a refresh on
                    // every 401, and concurrent ones must ask only once.
                    if let Some(bridge) = transport::current() {
                        bridge
                            .prepare_request(&r)
                            .map_err(|e| JsValue::from_str(&e.to_string()))?;
                    }
                }
            }
            Ok(r)
        });
        match prepared {
            Ok(r) => fetch(&r).await,
            // Only a stored token with characters no header may have.
            Err(_) => Ok(Reply {
                status: 401,
                body: String::new(),
            }),
        }
    }

    async fn renew(&self, credential: &str) -> Renewal {
        match self {
            Self::Standalone => renew_token(self, credential).await,
            Self::Embedded(refreshes) => {
                if console_refreshed().await {
                    refreshes.set(refreshes.get() + 1);
                    Renewal::Renewed
                } else {
                    Renewal::Refused
                }
            }
        }
    }
}

async fn fetch(request: &web_sys::Request) -> Result<Reply, NoAnswer> {
    let window = web_sys::window().ok_or(NoAnswer)?;
    let response: Response = JsFuture::from(window.fetch_with_request(request))
        .await
        .and_then(JsCast::dyn_into)
        .map_err(|_| NoAnswer)?;
    let body = JsFuture::from(response.text().map_err(|_| NoAnswer)?)
        .await
        .map_err(|_| NoAnswer)?;
    Ok(Reply {
        status: response.status(),
        body: body.as_string().unwrap_or_default(),
    })
}

/// `POST /auth/refresh`. It works for SSO sessions only; the server refuses
/// it for password sessions, which then end when the token expires.
async fn renew_token(transport: &Browser, credential: &str) -> Renewal {
    let request = Request {
        method: Method::Post,
        path: REFRESH.to_owned(),
        body: None,
    };
    let reply = match transport.send(credential, &request).await {
        Ok(reply) if reply.status >= 500 || reply.status == 429 => return Renewal::Unavailable,
        Ok(reply) => reply,
        Err(NoAnswer) => return Renewal::Unavailable,
    };
    // Another tab may have signed out or refreshed meanwhile. Its result
    // stands; storing ours would undo a sign-out.
    match stored(TOKEN_KEY) {
        None => return Renewal::Refused,
        Some(now) if now != credential => return Renewal::Renewed,
        Some(_) => {}
    }
    let body: Value = serde_json::from_str(&reply.body).unwrap_or_default();
    match body["access_token"].as_str() {
        Some(token) if reply.status == 200 && !token.is_empty() => {
            store(TOKEN_KEY, token);
            // finch needs it to end the identity provider's session.
            if let Some(id_token) = body["id_token"].as_str().filter(|t| !t.is_empty()) {
                store(ID_TOKEN_KEY, id_token);
            }
            Renewal::Renewed
        }
        _ => Renewal::Refused,
    }
}

/// Asks the console for a refresh and waits for its answer.
async fn console_refreshed() -> bool {
    let Some(bridge) = transport::current() else {
        return false;
    };
    let (answer, answered) = oneshot::channel();
    let answer = Rc::new(RefCell::new(Some(answer)));
    // Unsubscribes when dropped, at the end of this function.
    let _subscription = bridge.subscribe(Callback::from(move |message: ShellToTool| {
        if let ShellToTool::SessionRefreshed { ok, .. } = message
            && let Some(answer) = answer.borrow_mut().take()
        {
            // Fails only if nobody waits any more.
            let _ = answer.send(ok);
        }
    }));
    request_session_refresh();
    match select(answered, pin!(sleep(CONSOLE_REFRESH_WAIT))).await {
        Either::Left((ok, _)) => ok.unwrap_or(false),
        Either::Right(_) => false,
    }
}

fn storage() -> Option<web_sys::Storage> {
    web_sys::window()?.local_storage().ok()?
}

fn stored(key: &str) -> Option<String> {
    storage()?
        .get_item(key)
        .ok()?
        .filter(|value| !value.is_empty())
}

fn store(key: &str, value: &str) {
    // When storage is full or blocked, the next request simply gets a 401.
    let _ = storage().map(|s| s.set_item(key, value));
}

/// `exp` of a JWT, in seconds. Read without checking the signature: it only
/// decides when to ask for a new token.
fn expiry(token: &str) -> Option<f64> {
    let payload = token.split('.').nth(1)?;
    let payload = payload.replace('-', "+").replace('_', "/");
    let json = web_sys::window()?.atob(&payload).ok()?;
    serde_json::from_str::<Value>(&json).ok()?["exp"].as_f64()
}

/// Whether a storage event with this key can have changed the session.
/// `None` means the whole storage was cleared.
pub fn is_session_key(key: Option<&str>) -> bool {
    key.is_none_or(|k| k == TOKEN_KEY)
}
