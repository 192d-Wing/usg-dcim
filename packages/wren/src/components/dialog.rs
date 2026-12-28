use super::{Button, Problem, Variant};
use crate::api::Action;
use std::cell::RefCell;
use std::rc::Rc;
use wasm_bindgen::JsCast;
use web_sys::{HtmlDialogElement, HtmlElement};
use yew::prelude::*;

#[derive(Properties, PartialEq)]
pub struct DialogProps {
    /// Unique in the page; the heading's id derives from it.
    pub id: AttrValue,
    pub title: AttrValue,
    /// The address block the dialog is about. It leads the heading.
    #[prop_or_default]
    pub subject: Option<AttrValue>,
    /// The user wants to leave: Escape, or the browser closed the dialog.
    /// The owner then stops rendering it.
    pub onclose: Callback<()>,
    /// A write is under way: Escape does nothing.
    #[prop_or_default]
    pub busy: bool,
    pub children: Html,
}

/// A native modal dialog, open for as long as it is rendered:
///
/// ```ignore
/// if let Some(request) = &*cancelling {
///     <Dialog id="cancel" title="Cancel request" {onclose}>...</Dialog>
/// }
/// ```
///
/// Use `if let` as above, not `{ option }`. An `Option` in braces adds a node
/// when it turns to `Some`, and Yew matches unkeyed siblings from the end, so
/// it would rebuild the page behind and lose the opener.
///
/// The browser keeps focus inside and the page behind inert. Focus goes to
/// the element with `autofocus`, or the first control. Afterwards it returns
/// to where it was, or to the main region if that element is gone.
#[component]
pub fn Dialog(p: &DialogProps) -> Html {
    let node = use_node_ref();
    {
        let node = node.clone();
        use_effect_with((), move |()| {
            let opener = focused();
            let dialog = node.cast::<HtmlDialogElement>();
            if let Some(d) = &dialog {
                // Fails only if it is already open.
                let _ = d.show_modal();
            }
            move || {
                if let Some(d) = dialog.filter(HtmlDialogElement::open) {
                    d.close();
                }
                return_focus(opener);
            }
        });
    }
    // Escape is handled here because browsers let `cancel` be refused only
    // once: the next Escape would close a busy dialog.
    let onkeydown = {
        let (busy, onclose) = (p.busy, p.onclose.clone());
        Callback::from(move |e: KeyboardEvent| {
            if e.key() == "Escape" && !e.is_composing() {
                e.prevent_default();
                if !busy {
                    onclose.emit(());
                }
            }
        })
    };
    // Other ways to dismiss, such as the back gesture on Android.
    let oncancel = {
        let (busy, onclose) = (p.busy, p.onclose.clone());
        Callback::from(move |e: Event| {
            e.prevent_default();
            if !busy {
                onclose.emit(());
            }
        })
    };
    // The browser closed it anyway. The owner must hear of it, or show it
    // again, so that no invisible dialog stays rendered.
    let on_native_close = {
        let (busy, onclose, node) = (p.busy, p.onclose.clone(), node.clone());
        Callback::from(move |_: Event| match node.cast::<HtmlDialogElement>() {
            Some(d) if busy => drop(d.show_modal()),
            _ => onclose.emit(()),
        })
    };
    let heading = format!("{}-title", p.id);
    html! {
        <dialog
            ref={node}
            id={p.id.clone()}
            aria-labelledby={heading.clone()}
            class="m-auto w-full max-w-xl rounded border border-control bg-raised p-0 text-ink shadow-lg"
            {onkeydown}
            {oncancel}
            onclose={on_native_close}
        >
            <div class="p-5">
                <h2 id={heading} class="text-lg font-semibold">
                    if let Some(subject) = &p.subject {
                        <span class="mb-1 block"><super::Prefix value={subject} large={true} /></span>
                        <span class="sr-only">{ ": " }</span>
                    }
                    { &p.title }
                </h2>
                <div class="mt-3 space-y-4">{ p.children.clone() }</div>
            </div>
        </dialog>
    }
}

#[derive(Properties, PartialEq)]
pub struct ConfirmProps {
    pub id: AttrValue,
    pub title: AttrValue,
    #[prop_or_default]
    pub subject: Option<AttrValue>,
    /// The button that acts: "Delete pool".
    pub confirm: AttrValue,
    /// The button that leaves things as they are: "Keep pool".
    pub keep: AttrValue,
    /// The change takes something away.
    #[prop_or_default]
    pub danger: bool,
    pub action: Action,
    pub onconfirm: Callback<()>,
    pub onclose: Callback<()>,
    /// What will happen, and any fields.
    pub children: Html,
}

/// Asks before a change. It stays open, with the reason, when the change
/// fails, and cannot be left while the change is under way.
#[component]
pub fn Confirm(p: &ConfirmProps) -> Html {
    let onsubmit = p.onconfirm.reform(|e: SubmitEvent| e.prevent_default());
    let keep = p.onclose.reform(|_: MouseEvent| ());
    html! {
        <Dialog
            id={p.id.clone()} title={p.title.clone()} subject={p.subject.clone()}
            onclose={p.onclose.clone()} busy={p.action.busy}
        >
            <form novalidate={true} class="space-y-4" {onsubmit}>
                { p.children.clone() }
                <Problem error={p.action.error.clone()} />
                <DialogActions>
                    <Button disabled={p.action.busy} onclick={keep}>{ &p.keep }</Button>
                    <Button
                        submit={true} busy={p.action.busy}
                        variant={if p.danger { Variant::Danger } else { Variant::Primary }}
                    >
                        { &p.confirm }
                    </Button>
                </DialogActions>
            </form>
        </Dialog>
    }
}

/// The row of buttons that ends a dialog.
#[component]
pub fn DialogActions(p: &yew::html::ChildrenProps) -> Html {
    html! {
        <div class="flex flex-wrap justify-end gap-2 pt-1">{ p.children.clone() }</div>
    }
}

fn focused() -> Option<HtmlElement> {
    web_sys::window()?
        .document()?
        .active_element()?
        .dyn_into()
        .ok()
}

/// Runs after the current event, when the owner's other changes (such as a
/// removed row) are in the page too.
fn return_focus(opener: Option<HtmlElement>) {
    let opener = Rc::new(RefCell::new(opener));
    gloo_timers::callback::Timeout::new(0, move || {
        let usable = opener
            .borrow_mut()
            .take()
            .filter(|e| e.is_connected() && e.tag_name() != "BODY");
        // Something else may have taken focus on purpose, such as the next
        // item in a list.
        if focused().is_some_and(|now| now.tag_name() != "BODY" && Some(&now) != usable.as_ref()) {
            return;
        }
        match usable {
            // Failing to focus is harmless.
            Some(e) => drop(e.focus()),
            None => crate::routes::focus_main(),
        }
    })
    .forget();
}
