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

use crate::api::client::{Client, Transport};
use crate::api::types::Me;
use crate::api::{Api, ApiError};
use crate::base::{Base, use_base};
use gloo_events::EventListener;
use std::cell::RefCell;
use std::rc::Rc;
use wasm_bindgen::JsCast;
use yew::prelude::*;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Identity {
    pub id: Option<String>,
    pub email: Option<yew::AttrValue>,
    pub capabilities: Vec<String>,
}

impl From<Me> for Identity {
    fn from(me: Me) -> Self {
        let (id, email) = me.user.map(|u| (u.id, u.email)).unzip();
        Self {
            id,
            email: email.filter(|e| !e.is_empty()).map(Into::into),
            capabilities: me.capabilities,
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
    base == Base::Standalone || me.auth_mode == "console"
}

/// Finds out who is signed in and keeps that current.
#[component]
pub fn SessionProvider(p: &yew::html::ChildrenProps) -> Html {
    let base = use_base();
    let phase = use_state(|| Phase::Loading);
    // The identity on screen, for callbacks that outlive a render.
    let known = use_mut_ref(|| None::<Rc<Identity>>);
    let api: Api = {
        let phase = phase.setter();
        (*use_memo((), move |()| {
            let on_end = move || phase.set(Phase::Ended);
            Rc::new(Client::new(Browser::new(base), on_end))
        }))
        .clone()
    };

    let look_up = {
        let (api, phase, known) = (api.clone(), phase.setter(), known.clone());
        use_callback((), move |quiet: bool, ()| {
            let (api, phase, known) = (api.clone(), phase.clone(), known.clone());
            yew::platform::spawn_local(async move {
                match api.me().await {
                    Ok(me) if !expected(base, &me) => phase.set(Phase::NotConsole),
                    Ok(me) => {
                        let identity = Rc::new(Identity::from(me));
                        if replaces_user(&known, &identity) {
                            reload();
                            return;
                        }
                        *known.borrow_mut() = Some(identity.clone());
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

/// True when someone else signed in since `known` was loaded. Their screens
/// must not mix with data loaded for the previous user.
fn replaces_user(known: &RefCell<Option<Rc<Identity>>>, now: &Identity) -> bool {
    known.borrow().as_ref().is_some_and(|k| k.id != now.id)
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
                        if e.dyn_ref::<web_sys::PageTransitionEvent>()
                            .is_some_and(web_sys::PageTransitionEvent::persisted)
                        {
                            check();
                        }
                    }),
                ]
            });
        move || drop(listeners)
    });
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
    }

    #[test]
    fn a_different_user_is_noticed() {
        let a = Identity::from(me("local", "a@example.test"));
        let mut b = a.clone();
        b.capabilities = vec!["*".into()];
        let known = RefCell::new(None);
        assert!(!replaces_user(&known, &a));
        *known.borrow_mut() = Some(Rc::new(a));
        assert!(!replaces_user(&known, &b));
        b.id = Some("u2".into());
        assert!(replaces_user(&known, &b));
    }

    #[test]
    fn empty_email_is_none() {
        assert_eq!(Identity::from(me("local", "")).email, None);
    }
}
