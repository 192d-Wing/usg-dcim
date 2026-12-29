//! A text field with a list to choose from, for lists too long for a select.
//!
//! Follows the "editable combobox with listbox popup" pattern of the ARIA
//! Authoring Practices: focus stays in the field, and
//! `aria-activedescendant` names the entry that the arrow keys are on.

use super::fields::{Around, control, described_by, field, focus_field};
use web_sys::{Element, HtmlInputElement, ScrollIntoViewOptions, ScrollLogicalPosition};
use yew::prelude::*;

/// One entry of a [`ComboBox`].
#[derive(Clone, Debug, PartialEq)]
pub struct Entry {
    /// Unique in the list, and without spaces: it becomes part of an element id.
    pub key: AttrValue,
    pub content: Html,
}

#[derive(Properties, PartialEq)]
pub struct ComboBoxProps {
    pub id: AttrValue,
    pub label: AttrValue,
    /// Names the list and the button that opens it: "Address blocks".
    pub list_label: AttrValue,
    pub value: AttrValue,
    /// The user typed. The owner then finds other entries.
    pub oninput: Callback<String>,
    /// The user chose the entry at this place. The owner sets `value`.
    pub onpick: Callback<usize>,
    /// The list was opened, but not by typing.
    #[prop_or_default]
    pub onopen: Callback<()>,
    pub entries: Vec<Entry>,
    /// Below the entries, or alone if there are none: how many there are, that
    /// the search is running, or what to do if nothing was found.
    /// Read out, except while `waiting`.
    #[prop_or_default]
    pub note: Option<AttrValue>,
    /// The entries for `value` are not known yet. The owner passes none, and
    /// Enter waits for them.
    #[prop_or_default]
    pub waiting: bool,
    #[prop_or_default]
    pub maxlength: Option<u32>,
    #[prop_or_default]
    pub hint: Option<AttrValue>,
    #[prop_or_default]
    pub error: Option<AttrValue>,
}

/// The entry that an arrow key leads to. It goes round at both ends.
fn step(now: Option<usize>, count: usize, down: bool) -> Option<usize> {
    let last = count.checked_sub(1)?;
    Some(match (now, down) {
        (Some(at), true) if at < last => at + 1,
        (_, true) => 0,
        (Some(at), false) if at > 0 => at - 1,
        (_, false) => last,
    })
}

#[component]
pub fn ComboBox(p: &ComboBoxProps) -> Html {
    let open = use_state(|| false);
    // By key, so that it stays on its entry when the list changes.
    let active = use_state(|| None::<AttrValue>);
    let panel = use_node_ref();

    let at = active
        .as_ref()
        .filter(|_| *open)
        .and_then(|key| p.entries.iter().position(|e| e.key == *key));
    let list_id = format!("{}-list", p.id);
    let entry_id = |key: &str| format!("{}-{key}", p.id);
    let active_id = at.map(|at| entry_id(&p.entries[at].key));

    // The whole list comes into view when it opens or grows, then the entry.
    use_effect_with((*open, p.entries.len(), active_id.clone()), {
        let panel = panel.clone();
        move |(_, _, active_id)| {
            let entry = active_id
                .as_ref()
                .and_then(|id| web_sys::window()?.document()?.get_element_by_id(id));
            let nearest = ScrollIntoViewOptions::new();
            nearest.set_block(ScrollLogicalPosition::Nearest);
            for shown in panel.cast::<Element>().into_iter().chain(entry) {
                shown.scroll_into_view_with_scroll_into_view_options(&nearest);
            }
        }
    });

    let show = {
        let (open, onopen) = (open.clone(), p.onopen.clone());
        move || {
            if !*open {
                open.set(true);
                onopen.emit(());
            }
        }
    };
    let hide = {
        let (open, active) = (open.setter(), active.setter());
        move || {
            open.set(false);
            active.set(None);
        }
    };
    let pick = {
        let (hide, onpick) = (hide.clone(), p.onpick.clone());
        move |at: usize| {
            hide();
            onpick.emit(at);
        }
    };
    let oninput = {
        let (open, active, oninput) = (open.setter(), active.setter(), p.oninput.clone());
        Callback::from(move |e: InputEvent| {
            open.set(true);
            active.set(None);
            oninput.emit(e.target_unchecked_into::<HtmlInputElement>().value());
        })
    };
    let onkeydown = {
        let (show, hide, pick) = (show.clone(), hide.clone(), pick.clone());
        let (is_open, waiting, open, active) = (*open, p.waiting, open.setter(), active.setter());
        let keys: Vec<_> = p.entries.iter().map(|e| e.key.clone()).collect();
        Callback::from(move |e: KeyboardEvent| {
            // The keys belong to the input method while it is composing.
            if e.is_composing() {
                return;
            }
            match e.key().as_str() {
                // As in a select, Alt opens and closes without moving.
                "ArrowDown" if e.alt_key() => show(),
                "ArrowUp" if e.alt_key() => hide(),
                key @ ("ArrowDown" | "ArrowUp") => {
                    show();
                    active.set(step(at, keys.len(), key == "ArrowDown").map(|at| keys[at].clone()));
                }
                "Enter" => match at {
                    Some(at) => pick(at),
                    // Shows that the search is still running.
                    None if waiting => open.set(true),
                    // Submits the form.
                    None => return,
                },
                "Escape" if is_open => hide(),
                // These move the text cursor, so they leave the list.
                "Home" | "End" | "ArrowLeft" | "ArrowRight" => {
                    active.set(None);
                    return;
                }
                _ => return,
            }
            e.prevent_default();
        })
    };
    let onclick = {
        let show = show.clone();
        Callback::from(move |_: MouseEvent| show())
    };
    let toggle = {
        let (is_open, hide, id) = (*open, hide.clone(), p.id.clone());
        Callback::from(move |_: MouseEvent| {
            focus_field(&id);
            if is_open { hide() } else { show() }
        })
    };
    let onblur = Callback::from(move |_: FocusEvent| hide());
    // Focus stays in the field, whatever is clicked.
    let keep_focus = Callback::from(|e: MouseEvent| e.prevent_default());

    let listed = *open && !p.entries.is_empty();
    let entries = p.entries.iter().enumerate().map(|(i, entry)| {
        let on = at == Some(i);
        let onclick = {
            let pick = pick.clone();
            move |_: MouseEvent| pick(i)
        };
        html! {
            <li
                key={entry.key.to_string()}
                id={entry_id(&entry.key)}
                role="option"
                aria-selected={on.to_string()}
                class={classes!(
                    "cursor-pointer", "px-2.5", "py-1.5", "hover:bg-accent-soft",
                    on.then_some("bg-accent-soft outline-2 -outline-offset-2 outline-accent")
                )}
                {onclick}
            >
                { entry.content.clone() }
            </li>
        }
    });
    field(
        Around {
            id: &p.id,
            label: &p.label,
            optional: false,
            hint: &p.hint,
            error: &p.error,
        },
        html! {
            <div class="relative">
                <input
                    type="text"
                    id={p.id.clone()}
                    role="combobox"
                    value={p.value.clone()}
                    maxlength={p.maxlength.map(|n| n.to_string())}
                    class={control(p.error.is_some(), "pr-10")}
                    autocomplete="off"
                    autocapitalize="none"
                    spellcheck="false"
                    aria-autocomplete="list"
                    aria-expanded={listed.to_string()}
                    aria-controls={listed.then(|| list_id.clone())}
                    aria-activedescendant={active_id}
                    aria-required="true"
                    aria-invalid={p.error.is_some().then_some("true")}
                    aria-describedby={described_by(&p.id, p.hint.is_some(), p.error.is_some())}
                    {oninput}
                    {onkeydown}
                    {onclick}
                    {onblur}
                />
                // Not a tab stop: the arrow keys do the same from the field.
                <button
                    type="button"
                    tabindex="-1"
                    aria-label={p.list_label.clone()}
                    aria-expanded={listed.to_string()}
                    class="absolute inset-y-0 right-0 flex w-9 items-center justify-center text-muted hover:text-ink"
                    onmousedown={keep_focus.clone()}
                    onclick={toggle}
                >
                    <svg aria-hidden="true" viewBox="0 0 12 12" class="size-3" fill="none" stroke="currentColor" stroke-width="2">
                        <path d="M2 4l4 4 4-4" />
                    </svg>
                </button>
                if *open && (listed || p.note.is_some()) {
                    <div
                        ref={panel}
                        class="absolute inset-x-0 top-full z-10 mt-1 flex max-h-[min(20rem,60vh)] flex-col \
                               rounded border border-control bg-raised shadow-lg"
                        onmousedown={keep_focus}
                    >
                        if listed {
                            // Chromium makes a list that scrolls a tab stop otherwise.
                            <ul
                                id={list_id} role="listbox" tabindex="-1" aria-label={p.list_label.clone()}
                                class="min-h-0 divide-y divide-line overflow-y-auto"
                            >
                                { for entries }
                            </ul>
                        }
                        if let Some(note) = &p.note {
                            <div class={classes!("px-2.5", "py-1.5", "text-muted", listed.then_some("border-t border-line"))}>
                                { note }
                            </div>
                        }
                    </div>
                }
                // Always in the page: a region added together with its text is
                // often not read.
                <p role="status" class="sr-only">{ p.note.clone().filter(|_| *open && !p.waiting) }</p>
            </div>
        },
    )
}

/// Whether focus is in the field with this id.
pub fn has_focus(id: &str) -> bool {
    web_sys::window()
        .and_then(|w| w.document())
        .and_then(|d| d.active_element())
        .is_some_and(|e| e.id() == id)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn arrows_go_round() {
        for (now, count, down, want) in [
            (None, 3, true, Some(0)),
            (None, 3, false, Some(2)),
            (Some(0), 3, true, Some(1)),
            (Some(2), 3, true, Some(0)),
            (Some(2), 3, false, Some(1)),
            (Some(0), 3, false, Some(2)),
            (Some(0), 1, true, Some(0)),
            (None, 0, true, None),
            (None, 0, false, None),
        ] {
            assert_eq!(
                step(now, count, down),
                want,
                "{now:?} of {count}, down: {down}"
            );
        }
    }
}
