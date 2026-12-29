//! Who is signed in, and how that is known.
//!
//! - Standalone: finch's token in `localStorage`. Without a valid one the
//!   browser goes to finch's sign-in page and comes back.
//! - Embedded: the console gateway vouches for the user on every request.
//!   Nothing is read from or written to browser storage, and any failure ends
//!   on a screen of its own, never on the standalone sign-in.
//!
//! [`SessionProvider`] works out the [`Phase`]. The frame shows screens only in
//! [`Phase::Ready`], inside a [`Session`] that [`use_session`] returns.

mod browser;
mod caps;
mod screens;
mod sign_in;

pub use browser::Browser;
pub use caps::has_cap;
pub use screens::{HandshakeFailed, NotFramed, SessionScreen};
pub use sign_in::{encode_component, is_return_path, login_url};

use crate::api::client::{CONSOLE, Client, End, Transport};
use crate::api::types::Me;
use crate::api::{Api, ApiError};
use crate::base::{Base, use_base};
use gloo_events::EventListener;
use gloo_timers::callback::Timeout;
use std::cell::RefCell;
use std::rc::Rc;
use wasm_bindgen::JsCast;
use yew::prelude::*;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Identity {
    pub id: Option<String>,
    pub email: Option<yew::AttrValue>,
    pub capabilities: Vec<String>,
    /// Those held without a scope limit. `None` if the API does not say.
    pub unlimited: Option<Vec<String>>,
}

impl Identity {
    /// Whether to show what needs `capability` without a scope limit. An API
    /// that does not report limits leaves the decision to its own checks.
    pub fn can_unlimited(&self, capability: &str) -> bool {
        has_cap(&self.capabilities, capability)
            && self
                .unlimited
                .as_ref()
                .is_none_or(|held| has_cap(held, capability))
    }

    /// Whether `capability` is held, but only within a scope limit.
    pub fn is_limited(&self, capability: &str) -> bool {
        has_cap(&self.capabilities, capability) && !self.can_unlimited(capability)
    }
}

impl From<Me> for Identity {
    fn from(me: Me) -> Self {
        let (id, email) = me.user.map(|u| (u.id, u.email)).unzip();
        Self {
            id,
            email: email.filter(|e| !e.is_empty()).map(Into::into),
            capabilities: me.capabilities,
            unlimited: me.unlimited_capabilities,
        }
    }
}

/// The signed-in user and their API client. Only exists once both are known.
#[derive(Clone)]
pub struct Session {
    pub api: Api,
    pub identity: Rc<Identity>,
}

impl PartialEq for Session {
    fn eq(&self, other: &Self) -> bool {
        Rc::ptr_eq(&self.api, &other.api) && self.identity == other.identity
    }
}

impl Session {
    /// Whether to show what needs `capability`. The API still decides.
    pub fn can(&self, capability: &str) -> bool {
        has_cap(&self.identity.capabilities, capability)
    }
}

/// The session on any screen. Panics outside [`Phase::Ready`].
#[hook]
pub fn use_session() -> Session {
    use_context().expect("inside a ready session")
}

#[derive(Clone, PartialEq)]
pub enum Phase {
    /// The user is not known yet: show neither screens nor refusals.
    Loading,
    Ready(Session),
    Ended,
    /// The user could not be determined, but may still be signed in.
    Failed(ApiError),
    /// Embedded, but the API does not know this as a console session.
    NotConsole,
}

/// Context for the frame.
#[derive(Clone, PartialEq)]
pub struct SessionState {
    pub phase: Phase,
    /// Looks the user up again.
    pub retry: Callback<()>,
}

#[hook]
pub fn use_session_state() -> SessionState {
    use_context().expect("inside SessionProvider")
}

/// Whether `/auth/me` describes the kind of session this mode expects.
fn expected(base: Base, me: &Me) -> bool {
    base == Base::Standalone
        || me.auth_mode == CONSOLE && me.user.as_ref().is_some_and(|u| !u.id.is_empty())
}

/// Finds out who is signed in and keeps that current.
#[component]
pub fn SessionProvider(p: &yew::html::ChildrenProps) -> Html {
    let base = use_base();
    let phase = use_state(|| Phase::Loading);
    let api: Api = {
        let phase = phase.setter();
        (*use_memo((), move |()| {
            let on_end = move |why| match why {
                End::Over => phase.set(Phase::Ended),
                End::Replaced => {
                    // Takes the previous user's data off the screen at once.
                    phase.set(Phase::Loading);
                    reload();
                }
            };
            Rc::new(Client::new(Browser::new(base), on_end))
        }))
        .clone()
    };

    let look_up = {
        let (api, phase) = (api.clone(), phase.setter());
        use_callback((), move |quiet: bool, ()| {
            let (api, phase) = (api.clone(), phase.clone());
            yew::platform::spawn_local(async move {
                match api.me().await {
                    // Someone else: the page is being reloaded.
                    Ok(me) if !api.accept_user(&me) => {}
                    Ok(me) if !expected(base, &me) => phase.set(Phase::NotConsole),
                    Ok(me) => {
                        let identity = Rc::new(Identity::from(me));
                        phase.set(Phase::Ready(Session { api, identity }));
                    }
                    // Already in Phase::Ended through on_end.
                    Err(ApiError::SessionEnded) => {}
                    // A background check that fails changes nothing.
                    Err(_) if quiet => {}
                    Err(e) => phase.set(Phase::Failed(e)),
                }
            });
        })
    };
    {
        let look_up = look_up.clone();
        use_effect_with((), move |()| look_up.emit(false));
    }
    use_shared_sign_in(base, api.clone(), look_up.clone());
    use_console_user_check(base, look_up.clone());

    let retry = {
        let phase = phase.setter();
        use_callback((), move |(), ()| {
            api.resume();
            phase.set(Phase::Loading);
            look_up.emit(false);
        })
    };
    let state = SessionState {
        phase: (*phase).clone(),
        retry,
    };
    html! {
        <ContextProvider<SessionState> context={state}>
            { p.children.clone() }
        </ContextProvider<SessionState>>
    }
}

/// Standalone: follows sign-out, sign-in and refresh in other tabs, and
/// checks again when the browser brings back a page it had kept in memory,
/// for example with Back after signing out.
#[hook]
fn use_shared_sign_in(base: Base, api: Api, look_up: Callback<bool>) {
    use_effect_with((), move |()| {
        let check = move || {
            if api.transport().credential().is_none() {
                api.end();
            } else {
                look_up.emit(true);
            }
        };
        let listeners = (base == Base::Standalone)
            .then(web_sys::window)
            .flatten()
            .map(|window| {
                let on_storage = check.clone();
                [
                    EventListener::new(&window, "storage", move |e| {
                        let key = e
                            .dyn_ref::<web_sys::StorageEvent>()
                            .and_then(web_sys::StorageEvent::key);
                        if browser::is_session_key(key.as_deref()) {
                            on_storage();
                        }
                    }),
                    EventListener::new(&window, "pageshow", move |e| {
                        if was_kept(e) {
                            check();
                        }
                    }),
                ]
            });
        move || drop(listeners)
    });
}

/// Coming back to a tab causes several events at once.
const TOGETHER_MS: u32 = 50;

/// Embedded: asks who is signed in when the user comes back to the tab. The
/// console does not tell its frames when someone else signs in. The client
/// asks by itself before writes and after a refresh.
#[hook]
fn use_console_user_check(base: Base, look_up: Callback<bool>) {
    use_effect_with((), move |()| {
        let window = web_sys::window().filter(|_| base == Base::Embedded);
        let listeners = window.and_then(|window| {
            let document = window.document()?;
            let waiting = Rc::new(RefCell::new(None::<Timeout>));
            let check = move || {
                let done = waiting.clone();
                let look_up = look_up.clone();
                waiting.borrow_mut().get_or_insert_with(|| {
                    Timeout::new(TOGETHER_MS, move || {
                        done.borrow_mut().take();
                        look_up.emit(true);
                    })
                });
            };
            let (on_focus, on_show, page) = (check.clone(), check.clone(), document.clone());
            Some([
                EventListener::new(&document, "visibilitychange", move |_| {
                    if !page.hidden() {
                        check();
                    }
                }),
                EventListener::new(&window, "focus", move |_| on_focus()),
                EventListener::new(&window, "pageshow", move |e| {
                    if was_kept(e) {
                        on_show();
                    }
                }),
            ])
        });
        move || drop(listeners)
    });
}

/// Whether the browser brought back a page it had kept in memory.
fn was_kept(e: &web_sys::Event) -> bool {
    e.dyn_ref::<web_sys::PageTransitionEvent>()
        .is_some_and(web_sys::PageTransitionEvent::persisted)
}

fn reload() {
    if let Some(window) = web_sys::window() {
        // Fails only while the page is already being unloaded.
        let _ = window.location().reload();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::types::MeUser;

    fn me(mode: &str, email: &str) -> Me {
        Me {
            user: Some(MeUser {
                id: "u1".into(),
                email: email.into(),
            }),
            capabilities: vec![],
            unlimited_capabilities: None,
            auth_mode: mode.into(),
        }
    }

    #[test]
    fn embedded_accepts_console_sessions_only() {
        assert!(expected(Base::Embedded, &me("console", "")));
        for mode in ["", "local", "oidc", "api_token", "Console"] {
            assert!(!expected(Base::Embedded, &me(mode, "")), "{mode}");
            assert!(expected(Base::Standalone, &me(mode, "")), "{mode}");
        }
        // A user who cannot be told from another one is of no use here.
        let mut nobody = me("console", "");
        nobody.user.as_mut().expect("user").id.clear();
        assert!(!expected(Base::Embedded, &nobody));
        nobody.user = None;
        assert!(!expected(Base::Embedded, &nobody));
    }

    #[test]
    fn empty_email_is_none() {
        assert_eq!(Identity::from(me("local", "")).email, None);
    }

    #[test]
    fn limits_count_only_when_the_api_reports_them() {
        let holding = |unlimited: Option<&[&str]>| {
            let mut me = me("local", "");
            me.capabilities = vec!["lir:*:*".into(), "lir:pools:update".into()];
            me.unlimited_capabilities =
                unlimited.map(|held| held.iter().map(|&c| c.to_owned()).collect());
            Identity::from(me)
        };
        // (unlimited, create, update), each as (can_unlimited, is_limited).
        let (free, limited) = ((true, false), (false, true));
        for (unlimited, create, update) in [
            (None, free, free),
            (Some(&[][..]), limited, limited),
            (Some(&["lir:pools:update"][..]), limited, free),
            (Some(&["lir:*:*"][..]), free, free),
            (Some(&["*"][..]), free, free),
        ] {
            let who = holding(unlimited);
            let ask = |c| (who.can_unlimited(c), who.is_limited(c));
            assert_eq!(ask("lir:pools:create"), create, "{unlimited:?}");
            assert_eq!(ask("lir:pools:update"), update, "{unlimited:?}");
            // Not held at all: neither.
            assert_eq!(ask("ipam:vrfs:read"), (false, false), "{unlimited:?}");
        }
    }
}
