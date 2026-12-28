//! Lists that can be longer than one answer, a page at a time.

use crate::api::types::Page;
use crate::api::{Api, ApiError, LIST_LIMIT, Load, Resource, use_resource};
use crate::components::Button;
use std::future::Future;
use yew::prelude::*;

/// Rows on a page.
const PAGE: i64 = LIST_LIMIT as i64;

/// Where the last page starts.
fn last_offset(total: i64) -> i64 {
    (total.max(1) - 1) / PAGE * PAGE
}

/// Where to go from a page that turned out empty, because rows were removed
/// since its number was worked out. Always further back, so that it ends.
fn before_empty(offset: i64, total: i64) -> i64 {
    last_offset(total).min(offset - PAGE).max(0)
}

/// "201 to 400 of 731", unless everything is on one page.
pub fn range_note<T>(page: &Page<T>) -> Option<String> {
    let shown = i64::try_from(page.items.len()).unwrap_or(i64::MAX);
    (page.total > PAGE && shown > 0).then(|| {
        format!(
            "{} to {} of {}",
            page.offset + 1,
            page.offset + shown,
            page.total
        )
    })
}

/// Whether this is the end of a list of several pages.
pub fn is_last_of_many<T>(page: &Page<T>) -> bool {
    page.offset > 0 && page.offset == last_offset(page.total)
}

pub struct Paged<T> {
    /// The page on screen. An empty page in a list that is not empty counts as
    /// loading: another one takes its place.
    pub list: Resource<Page<T>>,
    /// For what names the list, which takes focus after a page change.
    pub heading: NodeRef,
    /// Goes to the page that starts at this row.
    pub turn: Callback<i64>,
    pub(super) offset: i64,
    pub(super) total: i64,
    /// Read out after a page change.
    pub(super) said: Option<AttrValue>,
}

/// Loads one page at a time. `fetch` gets the number of rows to skip.
#[hook]
pub fn use_paged<T, D, F, Fut>(deps: D, fetch: F) -> Paged<T>
where
    T: Clone + 'static,
    D: Clone + PartialEq + 'static,
    F: Fn(Api, D, i64) -> Fut + 'static,
    Fut: Future<Output = Result<Page<T>, ApiError>> + 'static,
{
    // Kept with the deps it belongs to: another list starts on its first page.
    let at = use_state(|| (deps.clone(), 0_i64));
    let offset = if at.0 == deps { at.1 } else { 0 };
    let mut list = use_resource((deps.clone(), offset), move |api, (deps, offset)| {
        fetch(api, deps, offset)
    });
    let heading = use_node_ref();
    let turning = use_mut_ref(|| false);
    let said = use_state(|| None::<AttrValue>);
    // Known while the next page loads, so that the buttons stay in place.
    let known_total = use_mut_ref(|| 0_i64);

    let page = list.load.ready();
    if let Some(page) = page {
        *known_total.borrow_mut() = page.total;
    }
    let total = *known_total.borrow();
    let empty = page.is_some_and(|p| p.items.is_empty());
    let emptied = empty && offset > 0;
    let note = page
        .filter(|_| !emptied)
        .map(|p| range_note(p).unwrap_or_else(|| "All rows are shown".into()));

    use_effect_with((emptied, offset, total), {
        let (at, deps) = (at.setter(), deps.clone());
        move |&(emptied, offset, total)| {
            if emptied {
                at.set((deps, before_empty(offset, total)));
            }
        }
    });
    use_effect_with((offset, note.is_some()), {
        let (turning, heading, said) = (turning.clone(), heading.clone(), said.setter());
        move |_| {
            if let Some(note) = note
                && turning.replace(false)
            {
                if let Some(heading) = heading.cast::<web_sys::HtmlElement>() {
                    // Failing to focus is harmless.
                    let _ = heading.focus();
                }
                said.set(Some(note.into()));
            }
        }
    });
    let turn = {
        let at = at.setter();
        Callback::from(move |offset: i64| {
            *turning.borrow_mut() = true;
            at.set((deps.clone(), offset));
        })
    };
    if emptied || empty && total > 0 && list.loading {
        list.load = Load::Loading;
    }
    Paged {
        list,
        heading,
        turn,
        offset,
        total,
        said: (*said).clone(),
    }
}

impl<T> Paged<T> {
    /// Goes above the list, outside of what the loading state replaces. `last`
    /// names the button for the last page.
    pub fn pager(&self, last: &'static str) -> Html {
        html! {
            <>
                // Always in the page: a region added together with its text is
                // often not read.
                <p role="status" class="sr-only">{ self.said.clone() }</p>
                { self.buttons("Pages", last) }
            </>
        }
    }

    /// The same buttons again, for the end of a long table.
    pub fn end_pager(&self) -> Html {
        html! {
            if self.list.load.ready().is_some() {
                { self.buttons("Pages, end of the list", "Last") }
            }
        }
    }

    fn buttons(&self, label: &'static str, last: &'static str) -> Html {
        let end = last_offset(self.total);
        let busy = self.list.loading;
        let button = |name: &'static str, to: i64, usable: bool| {
            // Not disabled while busy: that would take focus away.
            html! {
                <Button disabled={!usable && !busy} {busy} onclick={self.turn.reform(move |_| to)}>{ name }</Button>
            }
        };
        let (back, on) = (self.offset > 0, self.offset < end);
        html! {
            if back || on {
                <nav aria-label={label} class="my-3 flex flex-wrap gap-2">
                    { button("First", 0, back) }
                    { button("Previous", (self.offset - PAGE).max(0), back) }
                    { button("Next", (self.offset + PAGE).min(end), on) }
                    { button(last, end, on) }
                </nav>
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn page(offset: i64, shown: usize, total: i64) -> Page<()> {
        Page {
            items: vec![(); shown],
            total,
            limit: PAGE,
            offset,
        }
    }

    #[test]
    fn the_last_page_is_never_empty() {
        for (total, want) in [(0, 0), (1, 0), (200, 0), (201, 200), (400, 200), (401, 400)] {
            assert_eq!(last_offset(total), want, "{total}");
        }
    }

    #[test]
    fn an_empty_page_leads_back() {
        for (offset, total, want) in [
            (400, 400, 200),
            (400, 150, 0),
            (400, 0, 0),
            // The count was taken before the last row went.
            (200, 201, 0),
            (400, 401, 200),
        ] {
            assert_eq!(before_empty(offset, total), want, "{offset} of {total}");
        }
    }

    #[test]
    fn the_range_shows_only_with_several_pages() {
        assert_eq!(range_note(&page(0, 0, 0)), None);
        assert_eq!(range_note(&page(0, 200, 200)), None);
        assert_eq!(
            range_note(&page(0, 200, 201)).as_deref(),
            Some("1 to 200 of 201")
        );
        assert_eq!(
            range_note(&page(200, 200, 731)).as_deref(),
            Some("201 to 400 of 731")
        );
        assert_eq!(
            range_note(&page(600, 131, 731)).as_deref(),
            Some("601 to 731 of 731")
        );
    }

    #[test]
    fn the_end_of_a_long_list() {
        assert!(!is_last_of_many(&page(0, 3, 3)));
        assert!(!is_last_of_many(&page(200, 200, 450)));
        assert!(is_last_of_many(&page(400, 50, 450)));
        // One row was just decided.
        assert!(is_last_of_many(&page(400, 49, 449)));
    }
}
