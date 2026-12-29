//! Adding a source block to a pool: chosen from the free blocks in IPAM, or by
//! id for users who may not read them.

use super::parts::{Form, use_form};
use crate::api::types::{AvailableSupernet, Page, Pool};
use crate::api::{ApiError, Load, use_action, use_resource};
use crate::components::{
    Button, ComboBox, Entry, ErrorState, FieldError, InputKind, Prefix, Problem, TextField,
    Variant, error_for, focus_field, has_focus, use_announce,
};
use crate::session::use_session;
use gloo_timers::callback::Timeout;
use yew::prelude::*;

const FIELD: &str = "attach";
/// How long the user must pause before a search starts.
const PAUSE_MS: u32 = 250;
/// The longest search text the API takes.
const SEARCH_MAX: u32 = 100;

#[derive(Clone, Debug, Default, PartialEq)]
struct Wanted {
    /// What the field shows.
    text: String,
    /// The search whose answer the list shows. It follows `text` after a
    /// pause, but not when a choice fills in the field.
    search: String,
    /// Blocks added so far. Each one makes the list out of date.
    added: u32,
    chosen: Option<AvailableSupernet>,
}

impl Wanted {
    fn typed(&mut self, text: String) {
        self.text = text;
        self.chosen = None;
    }

    fn choose(&mut self, block: AvailableSupernet) {
        self.text.clone_from(&block.prefix);
        self.chosen = Some(block);
    }

    /// Empties the field, and shows every block again.
    fn clear(&mut self) {
        self.typed(String::new());
        self.search.clear();
    }

    /// For the id field. The text stays, but the id says more than the prefix.
    fn use_id(&mut self) {
        if let Some(block) = self.chosen.take() {
            self.text = block.id;
        }
    }

    /// Whether the search for the current text has yet to start.
    fn is_waiting(&self) -> bool {
        self.chosen.is_none() && self.text.trim() != self.search
    }

    /// The id to send, or what is wrong.
    fn check(&self, by_id: bool) -> Result<String, &'static str> {
        if by_id {
            let id = self.text.trim();
            return crate::api::is_uuid(id)
                .then(|| id.to_owned())
                .ok_or("Paste the full id of a supernet from IPAM");
        }
        self.chosen
            .as_ref()
            .map(|block| block.id.clone())
            .ok_or("Choose a block from the list")
    }
}

/// How the block is named.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Way {
    List,
    /// By id, because the user wants to. They can go back.
    Id,
    /// By id, because there is no list for this user.
    OnlyId,
}

/// The list of blocks is not for this user, or this API does not have it.
fn is_refused(error: &ApiError) -> bool {
    matches!(
        error,
        ApiError::MissingCapability(_)
            | ApiError::Http {
                status: 403 | 404,
                ..
            }
    )
}

#[derive(Properties, PartialEq)]
pub struct AttachProps {
    pub pool: Pool,
    pub onchanged: Callback<()>,
}

#[component]
pub fn Attach(p: &AttachProps) -> Html {
    let session = use_session();
    let may_list = session.can("ipam:supernets:read");
    let way = use_state(|| if may_list { Way::List } else { Way::OnlyId });
    let by_id = *way != Way::List;
    let api = session.api;
    let form = use_form(Wanted::default);
    let errors = use_state(Vec::new);
    // Raised to move focus to the field.
    let focus = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    // After the render: the error is then read out with the field, and a field
    // that takes the place of another is there.
    use_effect_with(*focus, |focus| {
        if *focus > 0 {
            focus_field(FIELD);
        }
    });
    let change = {
        let (way, errors, patch) = (way.setter(), errors.setter(), form.patch.clone());
        let focus = focus.clone();
        Callback::from(move |(to, focused): (Way, bool)| {
            patch.apply(move |wanted| match to {
                // An id finds nothing.
                Way::List => wanted.clear(),
                Way::Id | Way::OnlyId => wanted.use_id(),
            });
            if focused {
                focus.set(*focus + 1);
            }
            errors.set(Vec::new());
            way.set(to);
        })
    };
    let onsubmit = {
        let (action, form, errors) = (action.clone(), form.clone(), errors.clone());
        let focus = focus.clone();
        let (pool, name, onchanged) = (p.pool.id.clone(), p.pool.name.clone(), p.onchanged.clone());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let id = match form.now.check(by_id) {
                Ok(id) => id,
                Err(message) => {
                    errors.set(vec![FieldError::new(FIELD, message)]);
                    focus.set(*focus + 1);
                    return;
                }
            };
            errors.set(Vec::new());
            let (api, pool, announce) = (api.clone(), pool.clone(), announce.clone());
            let (patch, sent) = (form.patch.clone(), id.clone());
            let (onchanged, reload) = (onchanged.clone(), onchanged.clone());
            let said = format!("Source block added to {name}.");
            action.run(
                async move { api.attach_supernet(&pool, &id).await },
                move |()| {
                    patch.apply(move |wanted| {
                        wanted.added += 1;
                        // Unless the user went on to another one.
                        if wanted.check(by_id) == Ok(sent) {
                            wanted.clear();
                        }
                    });
                    onchanged.emit(());
                    announce.emit(said.into());
                },
                move || reload.emit(()),
            );
        })
    };
    // A choice settles it.
    let error = error_for(&errors, FIELD).filter(|_| form.now.chosen.is_none());
    // Always there: the list may lack blocks that the user can add by id.
    let other_way = match *way {
        Way::List => Some((Way::Id, "Enter a supernet id instead")),
        Way::Id => Some((Way::List, "Choose from the list instead")),
        Way::OnlyId => None,
    };
    html! {
        <form novalidate={true} class="mt-5 max-w-xl space-y-3" {onsubmit}>
            if by_id {
                <TextField
                    id={FIELD} label="Add a source block by supernet id" kind={InputKind::Code}
                    value={form.now.text.clone()} {error}
                    hint={format!(
                        "The id of an IPv{} supernet in IPAM. It must not belong to an organization or another pool",
                        p.pool.ip_family
                    )}
                    oninput={form.on(Wanted::typed)}
                />
            } else {
                <BlockPicker
                    pool={p.pool.clone()} {form} {error}
                    onrefused={change.reform(|focused| (Way::OnlyId, focused))}
                />
            }
            <Problem error={action.error.clone()} />
            <div class="flex flex-wrap items-center gap-x-6 gap-y-2">
                <Button submit={true} busy={action.busy}>{ "Add source block" }</Button>
                if let Some((to, label)) = other_way {
                    <Button variant={Variant::Quiet} onclick={change.reform(move |_| (to, true))}>{ label }</Button>
                }
            </div>
        </form>
    }
}

#[derive(Properties, PartialEq)]
struct BlockPickerProps {
    pool: Pool,
    form: Form<Wanted>,
    error: Option<AttrValue>,
    /// The API does not give this user the list. Says whether focus was in
    /// the field, which then goes away.
    onrefused: Callback<bool>,
}

#[component]
fn BlockPicker(p: &BlockPickerProps) -> Html {
    let wanted = &p.form.now;
    let found = use_resource(
        (p.pool.id.clone(), wanted.search.clone(), wanted.added),
        |api, (pool, search, _)| async move { api.available_supernets(&pool, &search).await },
    );
    let refused = matches!(&found.load, Load::Failed(e) if is_refused(e));
    use_effect_with(refused, {
        let onrefused = p.onrefused.clone();
        move |refused| {
            if *refused {
                onrefused.emit(has_focus(FIELD));
            }
        }
    });
    // Dropping the timer cancels it.
    let pause = use_mut_ref(|| None::<Timeout>);
    let oninput = {
        let (patch, pause) = (p.form.patch.clone(), pause.clone());
        Callback::from(move |text: String| {
            let later = patch.clone();
            *pause.borrow_mut() = Some(Timeout::new(PAUSE_MS, move || {
                later.apply(|wanted| {
                    if wanted.is_waiting() {
                        wanted.search = wanted.text.trim().to_owned();
                    }
                });
            }));
            patch.apply(move |wanted| wanted.typed(text));
        })
    };
    // Only the answer to the current text: anything else could be chosen by
    // mistake.
    let page = found.load.ready().filter(|_| !wanted.is_waiting()).cloned();
    let blocks = page.as_ref().map_or(&[][..], |page| &page.items);
    let onpick = {
        let (patch, page) = (p.form.patch.clone(), page.clone());
        Callback::from(move |at: usize| {
            if let Some(block) = page.as_ref().and_then(|page| page.items.get(at)).cloned() {
                patch.apply(move |wanted| wanted.choose(block));
            }
        })
    };
    let onretry = found.reload.reform(|()| {
        // The button goes away.
        focus_field(FIELD);
    });

    let family = p.pool.ip_family;
    let waiting =
        wanted.is_waiting() || wanted.chosen.is_none() && matches!(found.load, Load::Loading);
    let note = match (&page, &found.load) {
        (Some(page), _) => Some(summary(page, family)),
        // Below the field instead.
        (None, Load::Failed(_)) if !waiting => None,
        _ => Some("Searching…".into()),
    };
    let entries = blocks.iter().map(entry).collect::<Vec<_>>();
    html! {
        <>
            <ComboBox
                id={FIELD} label="Add a source block" list_label="Free blocks"
                value={wanted.text.clone()} maxlength={SEARCH_MAX} error={p.error.clone()}
                hint={format!("Search the free IPv{family} blocks in IPAM by address, name or fabric")}
                {entries} {note} {waiting} {oninput} {onpick} onopen={found.reload.clone()}
            />
            if let Load::Failed(error) = &found.load {
                if !refused {
                    <ErrorState title="Free blocks could not be loaded" error={error.clone()} {onretry} />
                }
            }
        </>
    }
}

/// How many blocks were found, and what to do if there are more, or none.
fn summary(page: &Page<AvailableSupernet>, ip_family: i16) -> AttrValue {
    match (page.cut_off(), page.items.len()) {
        (Some(cut), 1..) => format!("{cut}. Type more to narrow the list.").into(),
        (_, 0) => format!(
            "No free block found. Only fabrics that you can read in IPAM are searched. A missing block must first be added in IPAM. It must be IPv{ip_family}, large enough for this pool, and not belong to an organization or a pool."
        )
        .into(),
        (_, 1) => "1 block".into(),
        (_, n) => format!("{n} blocks").into(),
    }
}

/// Fabric and VRF tell equal prefixes apart.
fn entry(block: &AvailableSupernet) -> Entry {
    let place = format!("Fabric {}, VRF {}", block.fabric_name, block.vrf_name);
    let name = block.name.as_deref().unwrap_or("No name");
    Entry {
        key: block.id.clone().into(),
        content: html! {
            <>
                <span class="flex flex-wrap items-baseline gap-x-3">
                    <Prefix value={block.prefix.clone()} />
                    // Keeps the two apart when read out; the layout ignores it.
                    { " " }
                    <span class="min-w-0 wrap-anywhere">{ name }</span>
                </span>
                <span class="block text-xs text-muted wrap-anywhere">{ place }</span>
            </>
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const ID: &str = "0b9d6c1e-0000-4000-8000-000000000001";

    fn block() -> AvailableSupernet {
        AvailableSupernet {
            id: ID.into(),
            prefix: "2001:db8::/32".into(),
            name: None,
            fabric_name: "Campus".into(),
            vrf_name: "main".into(),
        }
    }

    #[test]
    fn only_a_choice_can_be_sent() {
        let mut wanted = Wanted::default();
        assert_eq!(wanted.check(false), Err("Choose a block from the list"));
        // The exact prefix is not enough: other fabrics can have it too.
        wanted.typed("2001:db8::/32".into());
        assert_eq!(wanted.check(false), Err("Choose a block from the list"));
        wanted.choose(block());
        assert_eq!(wanted.text, "2001:db8::/32");
        assert_eq!(wanted.check(false), Ok(ID.into()));
        wanted.typed("2001:db8::/3".into());
        assert!(wanted.check(false).is_err());
    }

    #[test]
    fn without_the_list_an_id_is_sent() {
        let mut wanted = Wanted::default();
        wanted.typed(format!(" {ID} "));
        assert_eq!(wanted.check(true), Ok(ID.into()));
        wanted.typed("2001:db8::/32".into());
        assert!(wanted.check(true).is_err());
    }

    #[test]
    fn the_id_field_keeps_what_was_typed_or_chosen() {
        let mut wanted = Wanted::default();
        wanted.typed("spare".into());
        wanted.use_id();
        assert_eq!(wanted.text, "spare");
        wanted.choose(block());
        wanted.use_id();
        assert_eq!(wanted.check(true), Ok(ID.into()));
    }

    #[test]
    fn a_choice_starts_no_search() {
        let mut wanted = Wanted::default();
        assert!(!wanted.is_waiting());
        wanted.typed(" ".into());
        assert!(!wanted.is_waiting(), "nothing to search for");
        wanted.typed("2001".into());
        assert!(wanted.is_waiting());
        wanted.choose(block());
        assert!(!wanted.is_waiting());
        assert_eq!(wanted.search, "");
    }

    #[test]
    fn counts_in_words() {
        let page = |shown, total| Page {
            items: vec![block(); shown],
            total,
            limit: 20,
            offset: 0,
        };
        for (shown, total, want) in [
            (1, 1, "1 block"),
            (20, 20, "20 blocks"),
            (
                20,
                57,
                "Showing the first 20 of 57. Type more to narrow the list.",
            ),
        ] {
            assert_eq!(summary(&page(shown, total), 6), want);
        }
        let none = summary(&page(0, 0), 6);
        assert!(none.starts_with("No free block found. Only fabrics that you can read"));
        assert!(none.contains("It must be IPv6"));
    }

    #[test]
    fn only_a_refusal_brings_back_the_id_field() {
        for (status, want) in [(403, true), (404, true), (400, false), (500, false)] {
            assert_eq!(is_refused(&ApiError::from_reply(status, "")), want);
        }
        assert!(is_refused(&ApiError::MissingCapability("x".into())));
        assert!(!is_refused(&ApiError::Offline));
    }
}
