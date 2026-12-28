//! Results of actions: shown at the top of the page and read out politely.

use yew::prelude::*;

#[derive(Clone, PartialEq)]
struct Announce(Callback<AttrValue>);

/// Reports a finished action: `announce.emit("Request cancelled".into())`.
/// The message stays until the next one or until the user dismisses it.
/// For failures use [`super::Problem`] next to the control instead.
#[hook]
pub fn use_announce() -> Callback<AttrValue> {
    use_context::<Announce>().expect("inside Announcer").0
}

/// Mount once around the screens.
#[component]
pub fn Announcer(p: &yew::html::ChildrenProps) -> Html {
    // The number makes a repeated message a new element, so it is read again.
    let message = use_state(|| None::<(u32, AttrValue)>);
    let count = use_mut_ref(|| 0_u32);
    let announce = {
        let message = message.setter();
        use_callback((), move |text, ()| {
            *count.borrow_mut() += 1;
            message.set(Some((*count.borrow(), text)));
        })
    };
    let dismiss = {
        let message = message.setter();
        Callback::from(move |_| {
            message.set(None);
            // The button that had focus is gone.
            crate::routes::focus_main();
        })
    };
    html! {
        <ContextProvider<Announce> context={Announce(announce)}>
            <div>
                // Always in the page: a region added together with its text is
                // often not read.
                <div role="status">
                    if let Some((n, text)) = &*message {
                        <p key={*n} class="rounded-t border-x border-t border-success bg-success-soft px-3 py-2 text-ink">
                            { text }
                        </p>
                    }
                </div>
                if message.is_some() {
                    <p class="mb-4 rounded-b border-x border-b border-success bg-success-soft px-2 pb-2">
                        <super::Button variant={super::Variant::Quiet} onclick={dismiss}>{ "Dismiss" }</super::Button>
                    </p>
                }
            </div>
            { p.children.clone() }
        </ContextProvider<Announce>>
    }
}
