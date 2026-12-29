//! Approvals: requests that wait for the registry, list and detail side by
//! side.

use super::paging::{Paged, is_last_of_many, range_note, use_paged};
use super::parts::{
    Form, LimitNote, NOTES_MAX, PageHead, choices_hint, limited_actions, lookup_hint, range, show,
    text, use_form, use_names, wanted_size,
};
use super::use_pending;
use crate::api::types::{AddressRequest, Page, Pool, RequestStatus};
use crate::api::{ApiError, Load, use_action, use_resource};
use crate::components::{
    Button, Choice, Confirm, Empty, ErrorSummary, FieldError, Prefix, Problem, SelectField,
    TextArea, Variant, When, error_for, use_announce,
};
use crate::session::use_session;
use futures::lock::Mutex;
use std::collections::HashMap;
use web_sys::HtmlElement;
use yew::prelude::*;

/// What the user has entered for one request, and how its approval went. Kept
/// for each request, so that work on one does not touch another.
#[derive(Clone, Default, PartialEq)]
struct Draft {
    pool: String,
    notes: String,
    busy: bool,
    errors: Vec<FieldError>,
    attempt: u32,
    problem: Option<ApiError>,
    /// "/28 for Harbor Logistics", for a problem whose request is not in the
    /// list on screen: someone else decided it first, or it is on another page.
    label: String,
}

type Drafts = HashMap<String, Draft>;

fn fits(pool: &Pool, r: &AddressRequest) -> bool {
    pool.enabled && pool.accepts(r.ip_family, r.prefix_length)
}

/// The chosen pool, unless the pool list has changed and it no longer fits.
/// The control then shows no choice, so none may be sent.
fn usable_pool(chosen: &str, pools: &Load<Page<Pool>>, r: &AddressRequest) -> String {
    pools
        .ready()
        .and_then(|page| page.items.iter().find(|p| p.id == chosen))
        .filter(|pool| fits(pool, r))
        .map(|pool| pool.id.clone())
        .unwrap_or_default()
}

/// Whether the signed-in user made the request, so that another person must
/// approve it. If either is unknown the server decides.
fn is_own(r: &AddressRequest, user: Option<&str>) -> bool {
    user.is_some_and(|id| !id.is_empty() && r.requester_user_id.as_deref() == Some(id))
}

/// The request shown: the chosen one while it is listed, else the first. On the
/// last of several pages, which "Oldest" opens, it is the oldest instead.
fn shown<'a>(page: &'a Page<AddressRequest>, chosen: Option<&str>) -> Option<&'a AddressRequest> {
    let items = &page.items;
    items
        .iter()
        .find(|r| Some(r.id.as_str()) == chosen)
        .or(if is_last_of_many(page) {
            items.last()
        } else {
            items.first()
        })
}

/// The request that follows `id`, or the one before if it is the last.
fn next_after(items: &[AddressRequest], id: &str) -> Option<String> {
    let at = items.iter().position(|r| r.id == id)?;
    items
        .get(at + 1)
        .or(at.checked_sub(1).and_then(|i| items.get(i)))
        .map(|r| r.id.clone())
}

/// Whether the element that had focus was removed.
fn focus_is_lost() -> bool {
    let document = web_sys::window().and_then(|w| w.document());
    document.is_some_and(|d| {
        d.active_element()
            .is_none_or(|e| Some(e) == d.body().map(Into::into))
    })
}

fn focus_detail(heading: &NodeRef) {
    match heading.cast::<web_sys::HtmlElement>() {
        // Failing to focus is harmless.
        Some(heading) => drop(heading.focus()),
        None => crate::routes::focus_main(),
    }
}

#[component]
pub fn Approvals() -> Html {
    let session = use_session();
    let me = &session.identity;
    let can_approve = me.can_unlimited("lir:requests:approve");
    let can_reject = me.can_unlimited("lir:requests:reject");
    let limited = limited_actions(
        me,
        &[
            ("lir:requests:approve", "approve"),
            ("lir:requests:reject", "reject"),
        ],
    );
    let paged = use_paged((), |api, (), offset| async move {
        api.requests(Some(RequestStatus::PendingApproval), offset)
            .await
    });
    let requests = &paged.list;
    let pools = use_resource((), |api, ()| async move { api.pools().await });
    let names = use_names();
    let pending = use_pending();
    let announce = use_announce();
    let chosen = use_mut_ref(|| None::<String>);
    let update = use_force_update();
    let drafts: Form<Drafts> = use_form(Drafts::new);
    let rejecting = use_state(|| None::<AddressRequest>);
    let detail = use_node_ref();
    // Raised when focus should follow the selection.
    let moves = use_state(|| 0_u32);
    let move_count = use_mut_ref(|| 0_u32);
    // One approval at a time: the server can give the same block to two that
    // run at once.
    let turn = use_memo((), |()| Mutex::new(()));

    let total = requests.load.ready().map(|page| page.total);
    use_effect_with((total, pending.update.clone()), |(total, update)| {
        if total.is_some() {
            update.emit(*total);
        }
    });
    let current = requests
        .load
        .ready()
        .and_then(|page| shown(page, chosen.borrow().as_deref()).map(|r| r.id.clone()));
    // A reload can take away the request being read, and focus with it.
    let before = use_mut_ref(|| None::<String>);
    use_effect_with(current, {
        let detail = detail.clone();
        move |current| {
            if before.replace(current.clone()).is_some() && focus_is_lost() {
                focus_detail(&detail);
            }
        }
    });
    use_effect_with(*moves, {
        let detail = detail.clone();
        move |moves| {
            if *moves > 0 {
                focus_detail(&detail);
            }
        }
    });

    let select = {
        let (chosen, moves) = (chosen.clone(), moves.setter());
        Callback::from(move |id: Option<String>| {
            *chosen.borrow_mut() = id;
            *move_count.borrow_mut() += 1;
            moves.set(*move_count.borrow());
            update.force_update();
        })
    };
    // After a decision: the row goes, and the user continues with the next
    // request unless they have already opened another one.
    let ondecided = {
        let (patch, reload) = (requests.patch.clone(), requests.reload.clone());
        let (chosen, select, drafts) = (chosen.clone(), select.clone(), drafts.patch.clone());
        Callback::from(move |id: String| {
            let (chosen, select, gone) = (chosen.clone(), select.clone(), id.clone());
            patch.apply(move |page| {
                let current = shown(page, chosen.borrow().as_deref()).map(|r| r.id.clone());
                let next = next_after(&page.items, &gone);
                page.remove(|r| r.id == gone);
                if current.as_deref() == Some(&gone) {
                    select.emit(next);
                } else {
                    // Keep showing it although "first" may now differ.
                    *chosen.borrow_mut() = current;
                }
            });
            drafts.apply(move |all| drop(all.remove(&id)));
            reload.emit(());
        })
    };
    let onapprove = {
        let (api, patch, reload) = (
            session.api.clone(),
            drafts.patch.clone(),
            requests.reload.clone(),
        );
        let (names, ondecided, reload_pools) =
            (names.clone(), ondecided.clone(), pools.reload.clone());
        let pools = pools.load.clone();
        Callback::from(move |request: AddressRequest| {
            let pools = pools.clone();
            let (api, patch, reload) = (api.clone(), patch.clone(), reload.clone());
            let (ondecided, announce, turn) = (ondecided.clone(), announce.clone(), turn.clone());
            let reload_pools = reload_pools.clone();
            let organization = names.get(&request.organization_id);
            patch.clone().apply(move |all| {
                let draft = all.entry(request.id.clone()).or_default();
                if draft.busy {
                    return;
                }
                draft.problem = None;
                draft.errors.clear();
                draft.pool = usable_pool(&draft.pool, &pools, &request);
                if draft.pool.is_empty() && request.pool_id.is_none() {
                    draft.errors.push(FieldError::new(
                        "approve-pool",
                        "Choose a pool to take the block from",
                    ));
                    draft.attempt += 1;
                    return;
                }
                draft.busy = true;
                draft.label = format!("/{} for {organization}", request.prefix_length);
                let (pool, notes) = (text(&draft.pool), text(&draft.notes));
                yew::platform::spawn_local(async move {
                    let _turn = turn.lock().await;
                    match api
                        .approve_request(&request.id, pool.as_deref(), notes.as_deref())
                        .await
                    {
                        Ok(done) => {
                            ondecided.emit(request.id);
                            announce.emit(
                                format!(
                                    "Approved. {organization} gets {}.",
                                    done.allocation.prefix
                                )
                                .into(),
                            );
                        }
                        Err(e) => {
                            if e.is_outdated() {
                                reload.emit(());
                                reload_pools.emit(());
                            }
                            patch.apply(move |all| {
                                let draft = all.entry(request.id).or_default();
                                draft.busy = false;
                                draft.problem = Some(e);
                            });
                        }
                    }
                });
            });
        })
    };

    let (reload, loading) = (requests.reload.clone(), requests.loading);
    let body = show(
        &requests.load,
        "Loading requests",
        "Requests could not be loaded",
        &requests.reload,
        |page| {
            let Some(current) = shown(page, chosen.borrow().as_deref()) else {
                return html! {
                    <Empty title={if can_approve || can_reject { "Nothing to decide." } else { "No requests are waiting." }}>
                        { "New requests appear here when you refresh." }
                    </Empty>
                };
            };
            let mut draft = drafts.now.get(&current.id).cloned().unwrap_or_default();
            draft.pool = usable_pool(&draft.pool, &pools.load, current);
            let onreject = {
                let (rejecting, request) = (rejecting.setter(), current.clone());
                Callback::from(move |()| rejecting.set(Some(request.clone())))
            };
            let onchange = {
                let (patch, id) = (drafts.patch.clone(), current.id.clone());
                Callback::from(move |(pool, notes): (Option<String>, Option<String>)| {
                    let id = id.clone();
                    patch.apply(move |all| {
                        let draft = all.entry(id).or_default();
                        draft.pool = pool.unwrap_or(std::mem::take(&mut draft.pool));
                        draft.notes = notes.unwrap_or(std::mem::take(&mut draft.notes));
                    });
                })
            };
            html! {
                <div class="@container">
                    <div class="grid items-start gap-6 @3xl:grid-cols-[minmax(15rem,20rem)_minmax(0,1fr)]">
                        <Queue
                            page={page.clone()} heading={paged.heading.clone()} current={current.id.clone()} onselect={select.reform(Some)}
                            organizations={page.items.iter().map(|r| names.get(&r.organization_id)).collect::<Vec<_>>()}
                            busy={page.items.iter().map(|r| drafts.now.get(&r.id).is_some_and(|d| d.busy)).collect::<Vec<_>>()}
                        />
                        <Detail
                            key={current.id.clone()} heading={detail.clone()} request={current.clone()}
                            organization={names.get(&current.organization_id)} pools={pools.load.clone()} {draft}
                            {can_approve} {can_reject} own={is_own(current, session.identity.id.as_deref())}
                            {onchange} onapprove={onapprove.reform({
                                let request = current.clone();
                                move |()| request.clone()
                            })} {onreject}
                        />
                    </div>
                </div>
            }
        },
    );
    let gone = requests.load.ready().map(|page| {
        let listed = |id: &String| page.items.iter().any(|r| r.id == *id);
        let mut gone: Vec<_> = drafts
            .now
            .iter()
            .filter(|(id, draft)| draft.problem.is_some() && !listed(id))
            .collect();
        gone.sort_by_key(|(id, _)| *id);
        gone.into_iter()
            .map(|(id, draft)| {
                let (patch, id) = (drafts.patch.clone(), id.clone());
                let key = id.clone();
                let dismiss = move |_| {
                    let id = id.clone();
                    patch.apply(move |all| drop(all.remove(&id)));
                    crate::routes::focus_main();
                };
                html! {
                    <div {key} class="mb-5 max-w-3xl space-y-2">
                        <p class="font-semibold">{ format!("{} is no longer on this page", draft.label) }</p>
                        <Problem error={draft.problem.clone()} />
                        <Button about={format!("message about {}", draft.label)} onclick={dismiss}>{ "Dismiss" }</Button>
                    </div>
                }
            })
            .collect::<Vec<_>>()
    });
    // What was typed is kept for when the user comes back to the request; old
    // refusals are not worth carrying along.
    let turn = {
        let (turn, chosen, patch) = (paged.turn.clone(), chosen.clone(), drafts.patch.clone());
        Callback::from(move |offset| {
            *chosen.borrow_mut() = None;
            patch.apply(|all| {
                for draft in all.values_mut() {
                    draft.problem = None;
                    draft.errors.clear();
                }
            });
            turn.emit(offset);
        })
    };
    let pager = Paged { turn, ..paged }.pager("Oldest");
    let onclose = {
        let rejecting = rejecting.setter();
        Callback::from(move |()| rejecting.set(None))
    };
    html! {
        <>
            <PageHead
                title="Approvals" lead="Requests that wait for the registry's decision, newest first."
                onrefresh={reload.clone()} refreshing={loading}
            />
            if let Some(limited) = limited {
                <LimitNote change={format!("{limited} requests")} />
            }
            { for gone.into_iter().flatten() }
            { pager }
            { body }
            if let Some(request) = &*rejecting {
                <RejectDialog
                    request={request.clone()} organization={names.get(&request.organization_id)}
                    {onclose} {ondecided} onoutdated={reload}
                />
            }
        </>
    }
}

#[derive(Properties, PartialEq)]
struct QueueProps {
    page: Page<AddressRequest>,
    heading: NodeRef,
    current: String,
    /// For each request, in order.
    organizations: Vec<AttrValue>,
    busy: Vec<bool>,
    onselect: Callback<String>,
}

#[component]
fn Queue(p: &QueueProps) -> Html {
    // The list scrolls by itself, and the open request can be anywhere in it.
    let (list, open) = (use_node_ref(), use_node_ref());
    use_effect_with(p.current.clone(), {
        let (list, open) = (list.clone(), open.clone());
        move |_| {
            if let (Some(list), Some(open)) =
                (list.cast::<HtmlElement>(), open.cast::<HtmlElement>())
            {
                let top = open.offset_top() - list.offset_top();
                let bottom = top + open.offset_height();
                if top < list.scroll_top() {
                    list.set_scroll_top(top);
                } else if bottom > list.scroll_top() + list.client_height() {
                    list.set_scroll_top(bottom - list.client_height());
                }
            }
        }
    });
    let entries = p.page.items.iter().zip(&p.organizations).zip(&p.busy).map(|((r, organization), busy)| {
        let current = r.id == p.current;
        let look = if current {
            "border-accent bg-accent-soft"
        } else {
            "border-transparent bg-raised hover:border-control"
        };
        let onclick = {
            let (onselect, id) = (p.onselect.clone(), r.id.clone());
            move |_| onselect.emit(id.clone())
        };
        html! {
            <li key={r.id.clone()} ref={if current { open.clone() } else { NodeRef::default() }}>
                <button
                    type="button" aria-current={current.then_some("true")} {onclick}
                    class={classes!("w-full", "border-l-4", "px-3", "py-2.5", "text-left", look)}
                >
                    <span class="flex items-baseline justify-between gap-3">
                        <span class="prefix text-base text-accent">{ format!("/{}", r.prefix_length) }</span>
                        <span class="text-xs text-muted">
                            if *busy { { "Approving" } } else { <When at={r.submitted_at.clone()} /> }
                        </span>
                    </span>
                    <span class="block wrap-anywhere">{ organization }</span>
                    <span class="block text-xs text-muted">{ wanted_size(r.ip_family, r.prefix_length) }</span>
                </button>
            </li>
        }
    });
    html! {
        <section aria-labelledby="queue">
            <h2 id="queue" ref={p.heading.clone()} tabindex="-1" class="mb-2 font-semibold outline-none">
                { format!("Waiting ({})", p.page.total) }
                if let Some(note) = range_note(&p.page) {
                    <span class="block font-normal text-muted">{ note }</span>
                }
            </h2>
            <ul ref={list} class="max-h-80 divide-y divide-line overflow-y-auto border-y border-line @3xl:max-h-[70vh]">
                { for entries }
            </ul>
        </section>
    }
}

#[derive(Properties, PartialEq)]
struct DetailProps {
    heading: NodeRef,
    request: AddressRequest,
    organization: AttrValue,
    pools: Load<Page<Pool>>,
    draft: Draft,
    can_approve: bool,
    can_reject: bool,
    /// The user made this request.
    own: bool,
    /// Pool and notes, whichever changed.
    onchange: Callback<(Option<String>, Option<String>)>,
    onapprove: Callback<()>,
    onreject: Callback<()>,
}

#[component]
fn Detail(p: &DetailProps) -> Html {
    let r = &p.request;
    let wanted = r.pool_id.as_ref().map(|id| match &p.pools {
        Load::Ready(page) => page
            .items
            .iter()
            .find(|pool| pool.id == *id)
            .map_or_else(|| super::parts::short(id), |pool| pool.name.clone().into()),
        _ => super::parts::short(id),
    });
    let may_approve = p.can_approve && !p.own;
    let onsubmit = p.onapprove.reform(|e: SubmitEvent| e.prevent_default());
    html! {
        <section aria-labelledby="request" class="border border-line bg-raised p-5">
            <h2 id="request" ref={p.heading.clone()} tabindex="-1" class="text-lg font-semibold outline-none">
                <Prefix value={format!("/{}", r.prefix_length)} large={true} />
                <span class="mt-0.5 block wrap-anywhere">
                    <span class="sr-only">{ "for " }</span>{ &p.organization }
                </span>
            </h2>
            <dl class="mt-4 grid grid-cols-[auto_1fr] gap-x-6 gap-y-2">
                <dt class="text-muted">{ "Size" }</dt>
                <dd>{ wanted_size(r.ip_family, r.prefix_length) }</dd>
                <dt class="text-muted">{ "Sent" }</dt>
                <dd><When at={r.submitted_at.clone()} /></dd>
                <dt class="text-muted">{ "Preferred pool" }</dt>
                <dd class="wrap-anywhere">{ wanted.clone().unwrap_or_else(|| "None".into()) }</dd>
                <dt class="text-muted">{ "Purpose" }</dt>
                <dd class="wrap-anywhere">{ r.purpose.clone().unwrap_or_else(|| "Not given".into()) }</dd>
                <dt class="text-muted">{ "Reason" }</dt>
                <dd class="max-w-prose whitespace-pre-line wrap-anywhere">{ &r.justification }</dd>
            </dl>
            if p.can_approve || p.can_reject {
                <form novalidate={true} class="mt-5 max-w-xl space-y-4 border-t border-line pt-5" {onsubmit}>
                    if may_approve {
                        <ApproveFields
                            request={r.clone()} {wanted} pools={p.pools.clone()} draft={p.draft.clone()}
                            onchange={p.onchange.clone()}
                        />
                    }
                    if p.can_approve && p.own {
                        <p>{ "You made this request. Another person must approve it." }</p>
                    }
                    if p.can_reject {
                        <p class="text-muted">{ "Rejecting is final. The organization would have to send a new request." }</p>
                    }
                    <div class="flex flex-wrap gap-2">
                        if may_approve {
                            <Button submit={true} variant={Variant::Primary} busy={p.draft.busy}>
                                { if p.draft.busy { "Approving" } else { "Approve" } }
                            </Button>
                        }
                        if p.can_reject {
                            <Button variant={Variant::Danger} disabled={p.draft.busy} onclick={p.onreject.reform(|_| ())}>
                                { "Reject" }
                            </Button>
                        }
                    </div>
                </form>
            }
        </section>
    }
}

#[derive(Properties, PartialEq)]
struct ApproveFieldsProps {
    request: AddressRequest,
    /// Name of the preferred pool.
    wanted: Option<AttrValue>,
    pools: Load<Page<Pool>>,
    draft: Draft,
    onchange: Callback<(Option<String>, Option<String>)>,
}

#[component]
fn ApproveFields(p: &ApproveFieldsProps) -> Html {
    let r = &p.request;
    let (choices, hint): (Vec<Choice>, AttrValue) = match &p.pools {
        Load::Loading => (Vec::new(), "Loading pools".into()),
        Load::Failed(e) => (Vec::new(), lookup_hint("Pools", e)),
        Load::Ready(page) => {
            let fitting: Vec<Choice> = page
                .items
                .iter()
                .filter(|pool| fits(pool, r))
                .map(|pool| {
                    let lengths = range(pool.min_prefix_length, pool.max_prefix_length);
                    Choice::new(pool.id.clone(), format!("{} ({lengths})", pool.name))
                })
                .collect();
            let preferred = page
                .items
                .iter()
                .find(|pool| Some(&pool.id) == r.pool_id.as_ref());
            let hint = if fitting.is_empty() {
                "No enabled pool gives out this size and IP version"
            } else if preferred.is_some_and(|pool| !fits(pool, r)) {
                "The preferred pool is disabled or does not give out this size. Choose another one"
            } else if r.pool_id.is_some() {
                "Only pools that fit are listed"
            } else {
                "The organization has no preference, so you must choose. Only pools that fit are listed"
            };
            (fitting, choices_hint(page, hint))
        }
    };
    let none = p.wanted.as_ref().map_or_else(
        || "Choose a pool".to_owned(),
        |name| format!("The preferred pool, {name}"),
    );
    html! {
        <>
            <ErrorSummary errors={p.draft.errors.clone()} attempt={p.draft.attempt} />
            <p>
                { "Approving takes a free block out of the pool and gives it to the organization. It then appears under Unassigned until someone moves it to a fabric." }
            </p>
            <SelectField
                id="approve-pool" label="Take the block from" none={AttrValue::from(none)} {choices} {hint}
                value={p.draft.pool.clone()} error={error_for(&p.draft.errors, "approve-pool")}
                disabled={p.draft.busy} onchange={p.onchange.reform(|v| (Some(v), None))}
            />
            <TextArea
                id="approve-notes" label="Notes" maxlength={NOTES_MAX} optional={true} rows={2} value={p.draft.notes.clone()}
                hint="The organization can read them" oninput={p.onchange.reform(|v| (None, Some(v)))}
            />
            <Problem error={p.draft.problem.clone()} />
        </>
    }
}

#[derive(Properties, PartialEq)]
struct RejectDialogProps {
    request: AddressRequest,
    organization: AttrValue,
    onclose: Callback<()>,
    ondecided: Callback<String>,
    onoutdated: Callback<()>,
}

#[component]
fn RejectDialog(p: &RejectDialogProps) -> Html {
    let api = use_session().api;
    let reason = use_state(String::new);
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let onconfirm = {
        let (action, reason) = (action.clone(), reason.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        let (id, length, organization) = (
            p.request.id.clone(),
            p.request.prefix_length,
            p.organization.clone(),
        );
        let (onclose, ondecided, onoutdated) =
            (p.onclose.clone(), p.ondecided.clone(), p.onoutdated.clone());
        Callback::from(move |()| {
            let Some(reason) = text(&reason) else {
                errors.set(vec![FieldError::new(
                    "reject-reason",
                    "Say why the request is rejected",
                )]);
                attempt.set(*attempt + 1);
                return;
            };
            errors.set(Vec::new());
            let (api, id, target) = (api.clone(), id.clone(), id.clone());
            let (onclose, ondecided, onoutdated) =
                (onclose.clone(), ondecided.clone(), onoutdated.clone());
            let announce = announce.clone();
            let said = format!("Request for /{length} from {organization} rejected.");
            action.run(
                async move { api.reject_request(&target, &reason).await },
                move |_| {
                    onclose.emit(());
                    ondecided.emit(id);
                    announce.emit(said.into());
                },
                move || onoutdated.emit(()),
            );
        })
    };
    let oninput = {
        let reason = reason.setter();
        Callback::from(move |v| reason.set(v))
    };
    html! {
        <Confirm
            id="reject-request" subject={format!("/{}", p.request.prefix_length)} title="Reject this request?"
            confirm="Reject request" keep="Go back" danger={true} {action} {onconfirm} onclose={p.onclose.clone()}
        >
            <p>{ format!("This is final. {} has to send a new request to try again.", p.organization) }</p>
            <ErrorSummary errors={(*errors).clone()} attempt={*attempt} />
            <TextArea
                id="reject-reason" label="Reason" maxlength={NOTES_MAX} value={(*reason).clone()} {oninput}
                hint="The organization can read it" error={error_for(&errors, "reject-reason")}
            />
        </Confirm>
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn own_requests_are_known_by_the_user_id() {
        let path = "tests/fixtures/api/requests.json";
        let page: Page<AddressRequest> =
            serde_json::from_str(&std::fs::read_to_string(path).expect(path)).expect(path);
        let mut r = page.items[0].clone();
        for (requester, user, own) in [
            (Some("a"), Some("a"), true),
            (Some("a"), Some("b"), false),
            (Some("a"), None, false),
            (None, Some("a"), false),
            (None, None, false),
            (Some(""), Some(""), false),
        ] {
            r.requester_user_id = requester.map(Into::into);
            assert_eq!(is_own(&r, user), own, "{requester:?} {user:?}");
        }
    }

    #[test]
    fn selection_moves_to_a_neighbour() {
        let path = "tests/fixtures/api/requests.json";
        let mut page: Page<AddressRequest> =
            serde_json::from_str(&std::fs::read_to_string(path).expect(path)).expect(path);
        for (r, id) in page.items.iter_mut().zip(["a", "b", "c"]) {
            r.id = id.into();
        }
        let items = &page.items;
        assert_eq!(next_after(items, "a").as_deref(), Some("b"));
        assert_eq!(next_after(items, "c").as_deref(), Some("b"));
        assert_eq!(next_after(items, "x"), None);
        assert_eq!(next_after(&items[..1], "a"), None);
        let open = |page: &Page<_>, chosen| shown(page, chosen).map(|r| r.id.clone());
        assert_eq!(open(&page, Some("b")).as_deref(), Some("b"));
        assert_eq!(open(&page, Some("x")).as_deref(), Some("a"));
        let mut end = page.clone();
        (end.offset, end.total) = (400, 403);
        assert_eq!(open(&end, None).as_deref(), Some("c"), "the oldest");
        assert_eq!(open(&end, Some("a")).as_deref(), Some("a"));
        end.items.clear();
        assert_eq!(open(&end, Some("a")), None);
        page.remove(|r| r.id == "a");
        assert_eq!((page.items.len(), page.total), (2, 730));
    }
}
