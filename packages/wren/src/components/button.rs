use yew::prelude::*;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Variant {
    /// The one main action of a screen or dialog.
    Primary,
    #[default]
    Secondary,
    /// In table rows and next to other actions.
    Quiet,
    /// Deletes or refuses something.
    Danger,
}

#[derive(Properties, PartialEq)]
pub struct ButtonProps {
    #[prop_or_default]
    pub variant: Variant,
    /// Submits the surrounding form.
    #[prop_or_default]
    pub submit: bool,
    #[prop_or_default]
    pub disabled: bool,
    /// Work is under way. Clicks do nothing, but the button keeps focus.
    #[prop_or_default]
    pub busy: bool,
    /// Gets focus when its dialog opens.
    #[prop_or_default]
    pub autofocus: bool,
    /// Adds what the action applies to, for people who hear buttons without
    /// their row: "Cancel" with "request for /28".
    #[prop_or_default]
    pub about: Option<AttrValue>,
    #[prop_or_default]
    pub onclick: Callback<MouseEvent>,
    pub children: Html,
}

#[component]
pub fn Button(p: &ButtonProps) -> Html {
    let look = match p.variant {
        Variant::Primary => {
            "border-transparent bg-accent font-semibold text-on-accent hover:bg-accent-hover"
        }
        Variant::Secondary => "border-control bg-raised text-ink hover:bg-accent-soft",
        Variant::Quiet => {
            "border-transparent text-accent underline-offset-2 hover:bg-accent-soft hover:text-ink hover:underline"
        }
        Variant::Danger => "border-danger bg-raised font-semibold text-danger hover:bg-danger-soft",
    };
    let size = match p.variant {
        // The margin lines its text up with the text around it.
        Variant::Quiet => "-mx-2 min-h-7 px-2 py-0.5",
        _ => "min-h-9 px-3.5 py-1.5",
    };
    let onclick = {
        let (busy, onclick) = (p.busy, p.onclick.clone());
        Callback::from(move |e: MouseEvent| {
            if busy {
                // Also stops a second submit.
                e.prevent_default();
            } else {
                onclick.emit(e);
            }
        })
    };
    html! {
        <button
            type={if p.submit { "submit" } else { "button" }}
            class={classes!(
                "inline-flex", "whitespace-nowrap", "in-[td]:whitespace-normal", "items-center", "justify-center", "gap-1.5", "rounded", "border",
                "disabled:cursor-not-allowed", "disabled:opacity-50", "aria-disabled:cursor-progress",
                "aria-disabled:opacity-70", size, look
            )}
            disabled={p.disabled}
            aria-disabled={p.busy.then_some("true")}
            autofocus={p.autofocus}
            {onclick}
        >
            { p.children.clone() }
            if let Some(about) = &p.about {
                <span class="sr-only">{ format!(" {about}") }</span>
            }
        </button>
    }
}
