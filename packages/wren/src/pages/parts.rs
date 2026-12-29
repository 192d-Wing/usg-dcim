//! Pieces that several screens share.

use crate::api::types::{Organization, Page};
use crate::api::{ApiError, Change, Load, Patch, use_resource};
use crate::components::{Button, ErrorState, Loading, block_size};
use crate::session::Identity;
use std::rc::Rc;
use yew::prelude::*;

#[derive(Properties, PartialEq)]
pub struct PageHeadProps {
    pub title: AttrValue,
    /// One or two sentences on what the screen is for.
    #[prop_or_default]
    pub lead: Option<AttrValue>,
    /// Shows a Refresh button.
    #[prop_or_default]
    pub onrefresh: Option<Callback<()>>,
    #[prop_or_default]
    pub refreshing: bool,
    /// The main action.
    #[prop_or_default]
    pub children: Html,
}

#[component]
pub fn PageHead(p: &PageHeadProps) -> Html {
    html! {
        <div class="mb-5 flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
            <div>
                <h1 class="text-xl font-semibold">{ &p.title }</h1>
                if let Some(lead) = &p.lead {
                    <p class="mt-1 max-w-prose text-muted">{ lead }</p>
                }
            </div>
            <div class="flex flex-wrap items-center gap-2">
                if let Some(refresh) = p.onrefresh.clone() {
                    <Button busy={p.refreshing} onclick={refresh.reform(|_| ())}>{ "Refresh" }</Button>
                }
                { p.children.clone() }
            </div>
        </div>
    }
}

#[derive(Properties, PartialEq)]
pub struct LimitNoteProps {
    /// What the user cannot do, such as "change pools".
    pub change: AttrValue,
}

/// Why a user who holds a capability does not see the actions it is for: they
/// affect all organizations, so the API wants it without a scope limit.
#[component]
pub fn LimitNote(p: &LimitNoteProps) -> Html {
    html! {
        <p class="mb-5 max-w-prose text-muted">
            { format!("Only administrators without a scope limit can {}.", p.change) }
        </p>
    }
}

/// The actions, each `(capability, words)`, whose capability the user holds
/// only within a scope limit, for a [`LimitNote`].
pub fn limited_actions(me: &Identity, actions: &[(&str, &str)]) -> Option<String> {
    let words: Vec<_> = actions
        .iter()
        .filter(|(capability, _)| me.is_limited(capability))
        .map(|(_, words)| *words)
        .collect();
    (!words.is_empty()).then(|| words.join(" or "))
}

/// Loading, failed, or the data.
pub fn show<T>(
    load: &Load<T>,
    loading: &'static str,
    failed: &'static str,
    retry: &Callback<()>,
    data: impl FnOnce(&T) -> Html,
) -> Html {
    match load {
        // Keyed, so that the skeleton's delay starts again on a retry.
        Load::Loading => html! { <Loading label={loading} /> },
        Load::Failed(error) => html! {
            <ErrorState title={failed} error={error.clone()} onretry={retry.clone()} />
        },
        Load::Ready(value) => data(value),
    }
}

/// Organization names for ids. While they load, or if they cannot be loaded,
/// the start of the id stands in, as in the list this replaces.
#[derive(Clone, PartialEq)]
pub struct Names(Load<Rc<Page<Organization>>>);

impl Names {
    pub fn get(&self, id: &str) -> AttrValue {
        self.0
            .ready()
            .and_then(|page| page.items.iter().find(|o| o.id == id))
            .map_or_else(|| short(id), |o| o.name.clone().into())
    }
}

#[hook]
pub fn use_names() -> Names {
    Names(use_resource((), |api, ()| async move { api.organizations().await }).load)
}

/// The start of an id, for something whose name is unknown.
pub fn short(id: &str) -> AttrValue {
    let start: String = id.chars().take(8).collect();
    format!("{start}…").into()
}

/// The lengths a pool gives out: "/24 to /28", or "/64".
pub fn range(min: i16, max: i16) -> String {
    if min == max {
        format!("/{min}")
    } else {
        format!("/{min} to /{max}")
    }
}

#[derive(Properties, PartialEq)]
pub struct WantedProps {
    pub ip_family: i16,
    pub prefix_length: i16,
}

/// The block a request asks for, before it has an address.
#[component]
pub fn Wanted(p: &WantedProps) -> Html {
    html! {
        <>
            <span class="prefix text-base text-accent">{ format!("/{}", p.prefix_length) }</span>
            <span class="block text-xs font-normal text-muted">{ wanted_size(p.ip_family, p.prefix_length) }</span>
        </>
    }
}

/// "IPv4, 16 addresses".
pub fn wanted_size(ip_family: i16, prefix_length: i16) -> String {
    match block_size(ip_family, prefix_length) {
        Some(size) => format!("IPv{ip_family}, {size}"),
        None => format!("IPv{ip_family}"),
    }
}

const CLIP: usize = 120;

#[derive(Properties, PartialEq)]
pub struct ClipProps {
    pub text: AttrValue,
    /// What the text is, for the button: "reason".
    pub what: AttrValue,
}

/// Text that users wrote, shortened in tables until asked for.
#[component]
pub fn Clip(p: &ClipProps) -> Html {
    let open = use_state(|| false);
    let cut = p.text.char_indices().nth(CLIP).map(|(at, _)| at);
    let Some(cut) = cut else {
        return html! { <span class="whitespace-pre-line wrap-anywhere">{ &p.text }</span> };
    };
    let toggle = {
        let open = open.clone();
        move |_| open.set(!*open)
    };
    html! {
        <>
            <span class="whitespace-pre-line wrap-anywhere">
                if *open { { &p.text } } else { { format!("{}…", p.text[..cut].trim_end()) } }
            </span>
            { " " }
            <button
                type="button" class="min-h-6 text-accent underline hover:text-accent-hover"
                aria-expanded={open.to_string()} onclick={toggle}
            >
                { if *open { "Show less" } else { "Show all" } }
                <span class="sr-only">{ format!(" of the {}", p.what) }</span>
            </button>
        </>
    }
}

/// "—" for sighted users, a word for the others.
pub fn none(word: &'static str) -> Html {
    html! {
        <span class="text-muted"><span aria-hidden="true">{ "—" }</span><span class="sr-only">{ word }</span></span>
    }
}

/// What the user has typed. Changes apply to the latest value, so an answer
/// that arrives late does not undo what was typed meanwhile.
#[derive(Clone)]
pub struct Form<T> {
    pub now: T,
    pub patch: Patch<T>,
}

impl<T: PartialEq> PartialEq for Form<T> {
    fn eq(&self, other: &Self) -> bool {
        self.now == other.now
    }
}

impl<T: 'static> Form<T> {
    /// A callback that stores a control's value.
    pub fn on<V: 'static>(&self, change: fn(&mut T, V)) -> Callback<V> {
        let patch = self.patch.clone();
        Callback::from(move |value: V| patch.apply(move |form| change(form, value)))
    }
}

#[hook]
pub fn use_form<T: Clone + 'static>(start: impl FnOnce() -> T) -> Form<T> {
    let form = use_mut_ref(start);
    let update = use_force_update();
    let now = form.borrow().clone();
    Form {
        now,
        patch: Patch::new(move |change: Change<T>| {
            change(&mut form.borrow_mut());
            update.force_update();
        }),
    }
}

/// The most characters that notes and reasons can have.
pub const NOTES_MAX: u32 = 2048;

/// Trimmed text, or `None` if nothing is left.
pub fn text(s: &str) -> Option<String> {
    let s = s.trim();
    (!s.is_empty()).then(|| s.to_owned())
}

/// A prefix length for the family, or what is wrong with it.
pub fn parse_length(input: &str, ip_family: i16) -> Result<i16, String> {
    let max = if ip_family == 4 { 32 } else { 128 };
    let digits = input.trim().trim_start_matches('/');
    digits
        .parse::<i16>()
        .ok()
        .filter(|n| (0..=max).contains(n) && digits.bytes().all(|b| b.is_ascii_digit()))
        .ok_or_else(|| format!("Enter a whole number from 0 to {max} for IPv{ip_family}"))
}

/// Why a lookup that only helps to fill in a form is missing.
pub fn lookup_hint(what: &str, error: &ApiError) -> AttrValue {
    format!("{what} could not be loaded. {error}").into()
}

/// The hint under a choice list. It starts with how much of the list is
/// missing, if not everything fits.
pub fn choices_hint<T>(page: &Page<T>, hint: &str) -> AttrValue {
    match page.cut_off() {
        Some(cut) => format!("{cut}. {hint}").into(),
        None => hint.to_owned().into(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lengths_are_whole_and_fit_the_family() {
        for (input, family, want) in [
            ("28", 4, Some(28)),
            (" /28 ", 4, Some(28)),
            ("0", 4, Some(0)),
            ("32", 4, Some(32)),
            ("33", 4, None),
            ("64", 6, Some(64)),
            ("128", 6, Some(128)),
            ("129", 6, None),
            ("", 4, None),
            ("28.5", 4, None),
            ("-1", 4, None),
            ("+8", 4, None),
            ("2 8", 4, None),
            ("99999", 6, None),
        ] {
            assert_eq!(parse_length(input, family).ok(), want, "{input} v{family}");
        }
        assert_eq!(
            parse_length("x", 6).unwrap_err(),
            "Enter a whole number from 0 to 128 for IPv6"
        );
    }

    #[test]
    fn a_cut_off_choice_list_says_so() {
        let mut page = Page {
            items: vec![1, 2],
            total: 2,
            limit: 2,
            offset: 0,
        };
        assert_eq!(choices_hint(&page, "Pick one"), "Pick one");
        page.total = 3;
        assert_eq!(
            choices_hint(&page, "Pick one"),
            "Showing the first 2 of 3. Pick one"
        );
    }

    #[test]
    fn words() {
        assert_eq!(range(24, 29), "/24 to /29");
        assert_eq!(range(64, 64), "/64");
        assert_eq!(wanted_size(4, 28), "IPv4, 16 addresses");
        assert_eq!(wanted_size(9, 28), "IPv9");
        assert_eq!(short("0b9d6c1e-0000"), "0b9d6c1e…");
        assert_eq!(text("  "), None);
        assert_eq!(text(" a "), Some("a".into()));
    }
}
