//! What the user sees while there is no usable session.

use super::sign_in::login_url;
use super::{Phase, use_session_state};
use crate::base::{Base, use_base};
use crate::components::{Button, ErrorState, Loading, Variant};
use yew::prelude::*;

#[derive(Properties, PartialEq)]
struct NoticeProps {
    title: AttrValue,
    children: Html,
}

/// A full-page notice. If the user was working in this document when it
/// appeared, focus goes to the heading, because the control they were on is
/// gone. On load, and while the console has focus, it stays where it is.
#[component]
fn Notice(p: &NoticeProps) -> Html {
    let heading = use_node_ref();
    {
        let heading = heading.clone();
        use_effect_with((), move |()| {
            let lost = web_sys::window()
                .and_then(|w| w.document())
                .is_some_and(|d| {
                    let on_body = d.active_element().is_none_or(|e| e.tag_name() == "BODY");
                    on_body && d.has_focus().unwrap_or(false)
                });
            if let Some(h) = heading.cast::<web_sys::HtmlElement>().filter(|_| lost) {
                // Failing to focus is harmless.
                let _ = h.focus();
            }
        });
    }
    html! {
        <div role="alert" class="max-w-prose">
            <h1 ref={heading} tabindex="-1" class="text-xl font-semibold outline-none">{ &p.title }</h1>
            { p.children.clone() }
        </div>
    }
}

/// The screen for every phase but [`Phase::Ready`].
#[component]
pub fn SessionScreen() -> Html {
    let state = use_session_state();
    let retry = {
        let retry = state.retry.clone();
        Callback::from(move |_: MouseEvent| retry.emit(()))
    };
    match (state.phase, use_base()) {
        (Phase::Ready(_), _) => Html::default(),
        (Phase::Loading, _) => html! { <Loading label="Checking your access" /> },
        (Phase::Ended, Base::Standalone) => html! { <ToSignIn /> },
        (Phase::Ended, Base::Embedded) => html! {
            <Notice title="Your session has ended">
                <p class="mt-2 text-muted">
                    { "Sign in to the console again, then try again here. If that does not help, close LIR and open it from the console." }
                </p>
                <p class="mt-4"><Button variant={Variant::Primary} onclick={retry}>{ "Try again" }</Button></p>
            </Notice>
        },
        (Phase::Failed(error), _) => html! {
            <ErrorState title="Your access could not be checked" {error} onretry={state.retry} />
        },
        (Phase::NotConsole, _) => html! {
            <Notice title="Not a console session">
                <p class="mt-2 text-muted">
                    { "The server does not accept the console as the source of your sign-in, so LIR cannot open here. Tell a DCIM administrator that console sign-in is not set up for LIR." }
                </p>
                <p class="mt-4"><Button onclick={retry}>{ "Try again" }</Button></p>
            </Notice>
        },
    }
}

/// Leaves for finch's sign-in page. The link is for the moment before the
/// browser goes, or if it does not.
#[component]
fn ToSignIn() -> Html {
    let url = use_memo((), |()| {
        web_sys::window().map(|w| w.location()).map_or_else(
            || login_url("", ""),
            |l| {
                login_url(
                    &l.pathname().unwrap_or_default(),
                    &l.search().unwrap_or_default(),
                )
            },
        )
    });
    use_effect_with(url.clone(), |url| {
        if let Some(w) = web_sys::window() {
            // Replaces this entry: Back must not return to a signed-out page.
            // If it fails, the link below still works.
            let _ = w.location().replace(url);
        }
    });
    html! {
        <Notice title="Sign in to continue">
            <p class="mt-2 text-muted">{ "Taking you to the DCIM sign-in page." }</p>
            <p class="mt-4">
                <a href={(*url).clone()} class="text-accent underline hover:text-accent-hover">
                    { "Go to sign-in" }
                </a>
            </p>
        </Notice>
    }
}

/// `/t/lir/` opened on its own, without the console around it.
#[component]
pub fn NotFramed() -> Html {
    html! {
        <Notice title="Open LIR from the console">
            <p class="mt-2 text-muted">
                { "This address works only inside the operations console. Open the console and choose LIR there." }
            </p>
        </Notice>
    }
}

#[derive(Properties, PartialEq)]
pub struct HandshakeFailedProps {
    pub onretry: Callback<()>,
}

/// Framed, but the console did not answer or its context could not be read.
#[component]
pub fn HandshakeFailed(p: &HandshakeFailedProps) -> Html {
    let onclick = {
        let onretry = p.onretry.clone();
        Callback::from(move |_: MouseEvent| onretry.emit(()))
    };
    html! {
        <Notice title="No connection to the console">
            <p class="mt-2 text-muted">
                { "The console did not confirm this session. Try again. If that does not help, close LIR and open it from the console." }
            </p>
            <p class="mt-4"><Button variant={Variant::Primary} {onclick}>{ "Try again" }</Button></p>
        </Notice>
    }
}
