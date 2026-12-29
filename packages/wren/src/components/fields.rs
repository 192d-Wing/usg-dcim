//! Form controls with label, hint and error.
//!
//! Every field is required unless marked `optional`. Put them in a form with
//! `novalidate`, check on submit, and pass each field its message with
//! [`error_for`]; [`ErrorSummary`] lists all of them on top.

use wasm_bindgen::JsCast;
use web_sys::{HtmlElement, HtmlInputElement, HtmlSelectElement, HtmlTextAreaElement};
use yew::prelude::*;

/// A message for one field.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FieldError {
    /// Id of the field.
    pub field: &'static str,
    /// Says what to do: "Enter a reason".
    pub message: AttrValue,
}

impl FieldError {
    pub fn new(field: &'static str, message: impl Into<AttrValue>) -> Self {
        Self {
            field,
            message: message.into(),
        }
    }
}

pub fn error_for(errors: &[FieldError], field: &str) -> Option<AttrValue> {
    errors
        .iter()
        .find(|e| e.field == field)
        .map(|e| e.message.clone())
}

/// What every field shows around its control.
pub(super) struct Around<'a> {
    pub id: &'a AttrValue,
    pub label: &'a AttrValue,
    pub optional: bool,
    pub hint: &'a Option<AttrValue>,
    pub error: &'a Option<AttrValue>,
}

/// Label above, then hint, error and the control. A function and not a
/// component, because each component adds to the download.
pub(super) fn field(p: Around, control: Html) -> Html {
    html! {
        <div>
            <label for={p.id} class="block font-semibold">
                { p.label }
                if p.optional {
                    <span class="font-normal text-muted">{ " (optional)" }</span>
                }
            </label>
            { notes(p.id, p.hint, p.error) }
            <div class="mt-1.5">{ control }</div>
        </div>
    }
}

fn notes(id: &str, hint: &Option<AttrValue>, error: &Option<AttrValue>) -> Html {
    html! {
        <>
            if let Some(hint) = hint {
                <p id={format!("{id}-hint")} class="max-w-prose text-muted">{ hint }</p>
            }
            if let Some(error) = error {
                <p id={format!("{id}-error")} class="max-w-prose font-semibold text-danger">{ error }</p>
            }
        </>
    }
}

/// `aria-describedby` for the notes that are shown.
pub(super) fn described_by(id: &str, hint: bool, error: bool) -> Option<String> {
    match (hint, error) {
        (true, true) => Some(format!("{id}-hint {id}-error")),
        (true, false) => Some(format!("{id}-hint")),
        (false, true) => Some(format!("{id}-error")),
        (false, false) => None,
    }
}

pub(super) fn control(error: bool, more: &'static str) -> Classes {
    classes!(
        "block",
        "w-full",
        "rounded",
        "border",
        "bg-raised",
        "px-2.5",
        "py-1.5",
        "text-ink",
        "disabled:bg-sunken",
        "disabled:text-muted",
        if error {
            "border-danger"
        } else {
            "border-control"
        },
        more,
    )
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum InputKind {
    #[default]
    Text,
    /// Digits. The value stays text, so the form can explain what is wrong.
    Number,
    /// An id or address: monospace, no spelling or capitals help.
    Code,
}

#[derive(Properties, PartialEq)]
pub struct TextFieldProps {
    pub id: AttrValue,
    pub label: AttrValue,
    pub value: AttrValue,
    pub oninput: Callback<String>,
    #[prop_or_default]
    pub kind: InputKind,
    /// The most characters the database column takes.
    #[prop_or_default]
    pub maxlength: Option<u32>,
    #[prop_or_default]
    pub optional: bool,
    #[prop_or_default]
    pub disabled: bool,
    #[prop_or_default]
    pub hint: Option<AttrValue>,
    #[prop_or_default]
    pub error: Option<AttrValue>,
}

#[component]
pub fn TextField(p: &TextFieldProps) -> Html {
    let oninput = {
        let oninput = p.oninput.clone();
        Callback::from(move |e: InputEvent| {
            oninput.emit(e.target_unchecked_into::<HtmlInputElement>().value());
        })
    };
    let code = p.kind == InputKind::Code;
    let look = match p.kind {
        InputKind::Text => "",
        InputKind::Number => "max-w-28 tabular-nums",
        InputKind::Code => "font-mono",
    };
    field(
        Around {
            id: &p.id,
            label: &p.label,
            optional: p.optional,
            hint: &p.hint,
            error: &p.error,
        },
        html! {
            <input
                type="text"
                id={p.id.clone()}
                value={p.value.clone()}
                maxlength={p.maxlength.map(|n| n.to_string())}
                class={control(p.error.is_some(), look)}
                inputmode={(p.kind == InputKind::Number).then_some("numeric")}
                autocomplete="off"
                autocapitalize={code.then_some("none")}
                spellcheck={code.then_some("false")}
                disabled={p.disabled}
                aria-required={(!p.optional).then_some("true")}
                aria-invalid={p.error.is_some().then_some("true")}
                aria-describedby={described_by(&p.id, p.hint.is_some(), p.error.is_some())}
                {oninput}
            />
        },
    )
}

#[derive(Properties, PartialEq)]
pub struct TextAreaProps {
    pub id: AttrValue,
    pub label: AttrValue,
    pub value: AttrValue,
    pub oninput: Callback<String>,
    #[prop_or(3)]
    pub rows: u32,
    /// The most characters the database column takes.
    #[prop_or_default]
    pub maxlength: Option<u32>,
    #[prop_or_default]
    pub optional: bool,
    #[prop_or_default]
    pub hint: Option<AttrValue>,
    #[prop_or_default]
    pub error: Option<AttrValue>,
}

#[component]
pub fn TextArea(p: &TextAreaProps) -> Html {
    let oninput = {
        let oninput = p.oninput.clone();
        Callback::from(move |e: InputEvent| {
            oninput.emit(e.target_unchecked_into::<HtmlTextAreaElement>().value());
        })
    };
    field(
        Around {
            id: &p.id,
            label: &p.label,
            optional: p.optional,
            hint: &p.hint,
            error: &p.error,
        },
        html! {
            <textarea
                id={p.id.clone()}
                value={p.value.clone()}
                rows={p.rows.to_string()}
                maxlength={p.maxlength.map(|n| n.to_string())}
                class={control(p.error.is_some(), "")}
                aria-required={(!p.optional).then_some("true")}
                aria-invalid={p.error.is_some().then_some("true")}
                aria-describedby={described_by(&p.id, p.hint.is_some(), p.error.is_some())}
                {oninput}
            />
        },
    )
}

/// One entry of a [`SelectField`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Choice {
    pub value: AttrValue,
    pub label: AttrValue,
}

impl Choice {
    pub fn new(value: impl Into<AttrValue>, label: impl Into<AttrValue>) -> Self {
        Self {
            value: value.into(),
            label: label.into(),
        }
    }
}

#[derive(Properties, PartialEq)]
pub struct SelectFieldProps {
    pub id: AttrValue,
    pub label: AttrValue,
    /// The value of the chosen entry. Empty means none.
    pub value: AttrValue,
    pub choices: Vec<Choice>,
    /// The entry for the empty value: "No preference", "Choose a fabric".
    #[prop_or_default]
    pub none: Option<AttrValue>,
    pub onchange: Callback<String>,
    #[prop_or_default]
    pub optional: bool,
    #[prop_or_default]
    pub disabled: bool,
    #[prop_or_default]
    pub hint: Option<AttrValue>,
    #[prop_or_default]
    pub error: Option<AttrValue>,
}

#[component]
pub fn SelectField(p: &SelectFieldProps) -> Html {
    let node = use_node_ref();
    // The `selected` attribute stops working once the user has chosen, so the
    // value is set directly, after the entries are in place.
    use_effect_with((p.value.clone(), p.choices.clone()), {
        let node = node.clone();
        move |(value, _)| {
            if let Some(select) = node.cast::<HtmlSelectElement>() {
                select.set_value(value);
            }
        }
    });
    let onchange = {
        let onchange = p.onchange.clone();
        Callback::from(move |e: Event| {
            if let Some(select) = e
                .target()
                .and_then(|t| t.dyn_into::<HtmlSelectElement>().ok())
            {
                onchange.emit(select.value());
            }
        })
    };
    let choices = p
        .none
        .iter()
        .map(|label| Choice::new("", label.clone()))
        .chain(p.choices.iter().cloned())
        .map(|c| html! { <option key={c.value.to_string()} value={c.value.clone()}>{ c.label }</option> });
    field(
        Around {
            id: &p.id,
            label: &p.label,
            optional: p.optional,
            hint: &p.hint,
            error: &p.error,
        },
        html! {
            <select
                ref={node}
                id={p.id.clone()}
                class={control(p.error.is_some(), "")}
                disabled={p.disabled}
                aria-required={(!p.optional).then_some("true")}
                aria-invalid={p.error.is_some().then_some("true")}
                aria-describedby={described_by(&p.id, p.hint.is_some(), p.error.is_some())}
                {onchange}
            >
                { for choices }
            </select>
        },
    )
}

#[derive(Properties, PartialEq)]
pub struct CheckboxFieldProps {
    pub id: AttrValue,
    pub label: AttrValue,
    pub checked: bool,
    pub onchange: Callback<bool>,
    #[prop_or_default]
    pub hint: Option<AttrValue>,
}

#[component]
pub fn CheckboxField(p: &CheckboxFieldProps) -> Html {
    let onchange = {
        let onchange = p.onchange.clone();
        Callback::from(move |e: Event| {
            onchange.emit(e.target_unchecked_into::<HtmlInputElement>().checked());
        })
    };
    html! {
        <div>
            <label for={p.id.clone()} class="inline-flex min-h-6 items-center gap-2 font-semibold">
                <input
                    type="checkbox"
                    id={p.id.clone()}
                    checked={p.checked}
                    class="size-4 accent-accent"
                    aria-describedby={described_by(&p.id, p.hint.is_some(), false)}
                    {onchange}
                />
                { &p.label }
            </label>
            { notes(&p.id, &p.hint, &None) }
        </div>
    }
}

#[derive(Properties, PartialEq)]
pub struct ErrorSummaryProps {
    pub errors: Vec<FieldError>,
    /// Raise it on every submit with errors, so the summary takes focus again.
    pub attempt: u32,
}

/// Everything that is wrong with the form, on top of it. It takes focus after
/// a failed submit; each entry leads to its field.
#[component]
pub fn ErrorSummary(p: &ErrorSummaryProps) -> Html {
    let node = use_node_ref();
    use_effect_with(p.attempt, {
        let node = node.clone();
        move |_| {
            // Not rendered while there are no errors.
            if let Some(summary) = node.cast::<HtmlElement>() {
                let _ = summary.focus();
            }
        }
    });
    if p.errors.is_empty() {
        return Html::default();
    }
    let entries = p.errors.iter().map(|e| {
        let field = e.field;
        // Not a link: with a base tag, "#id" leaves the page.
        html! {
            <li>
                <button
                    type="button"
                    class="min-h-6 text-left text-danger underline"
                    onclick={move |_| focus_field(field)}
                >
                    { &e.message }
                </button>
            </li>
        }
    });
    html! {
        <div
            ref={node}
            role="group"
            tabindex="-1"
            aria-label="Problems in this form"
            class="rounded border border-danger bg-danger-soft px-3 py-2"
        >
            <p class="font-semibold">{ "Check these fields" }</p>
            <ul class="mt-1 list-disc pl-5">{ for entries }</ul>
        </div>
    }
}

/// Moves focus to the control with this id.
pub fn focus_field(id: &str) {
    if let Some(field) = web_sys::window()
        .and_then(|w| w.document())
        .and_then(|d| d.get_element_by_id(id))
        .and_then(|e| e.dyn_into::<HtmlElement>().ok())
    {
        let _ = field.focus();
    }
}
