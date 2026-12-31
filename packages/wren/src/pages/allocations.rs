//! Allocations: the blocks organizations hold, from hand-out to return.

use super::paging::{range_note, use_paged};
use super::parts::{Clip, LimitNote, NOTES_MAX, PageHead, limited_actions, show, text, use_names};
use crate::api::types::{Allocation, AllocationStatus, ArinStatus};
use crate::api::{Api, ApiError, Load, use_action, use_resource};
use crate::components::{
    AllocationState, ArinState, Button, Column, Confirm, DataTable, Dialog, DialogActions, Empty,
    ErrorSummary, FieldError, Prefix, Problem, Row, TextArea, Variant, When, error_for,
    use_announce,
};
use crate::session::use_session;
use yew::prelude::*;

#[derive(Clone, Copy, PartialEq)]
enum Step {
    Return,
    ConfirmReturn,
}

#[component]
pub fn Allocations() -> Html {
    let session = use_session();
    let me = &session.identity;
    let can_return = session.can("lir:allocations:return-request");
    let can_confirm = me.can_unlimited("lir:allocations:return-confirm");
    let can_retry = me.can_unlimited("lir:allocations:arin-retry");
    let limited = limited_actions(
        me,
        &[
            ("lir:allocations:return-confirm", "confirm returns"),
            ("lir:allocations:arin-retry", "retry ARIN"),
        ],
    );
    let paged = use_paged((), |api, (), offset| async move {
        api.allocations(None, offset).await
    });
    let allocations = &paged.list;
    let names = use_names();
    let asking = use_state(|| None::<(Step, Allocation)>);
    let retrying = use_state(|| None::<Allocation>);

    let row = |a: &Allocation| {
        let button = |step, variant, label: &str| {
            let (asking, target) = (asking.setter(), a.clone());
            html! {
                <Button {variant} about={a.prefix.clone()} onclick={move |_| asking.set(Some((step, target.clone())))}>
                    { label }
                </Button>
            }
        };
        let retry_button = |a: &Allocation| {
            let (retrying, target) = (retrying.setter(), a.clone());
            html! {
                <Button
                    variant={Variant::Quiet} about={a.prefix.clone()}
                    onclick={move |_| retrying.set(Some(target.clone()))}
                >
                    { "Retry ARIN" }
                </Button>
            }
        };
        Row {
            key: a.id.clone(),
            cells: vec![
                html! { <Prefix value={a.prefix.clone()} /> },
                html! {
                    <>
                        <AllocationState status={a.status.clone()} />
                        if let Some(reason) = a.return_reason.clone().filter(|r| !r.is_empty()) {
                            <span class="mt-1 block text-xs"><Clip text={reason} what="return reason" /></span>
                        }
                    </>
                },
                html! { names.get(&a.organization_id) },
                html! {
                    <>
                        <ArinState
                            status={a.arin_status.clone()} attempts={a.arin_attempts}
                            last_error={a.arin_last_error.clone().map(AttrValue::from)}
                        />
                        if let Some(handle) = &a.arin_net_handle {
                            <span class="mt-1 block font-mono text-xs wrap-anywhere">{ handle }</span>
                        }
                        if can_retry && can_retry_arin(a) {
                            <span class="mt-1 block">{ retry_button(a) }</span>
                        }
                    </>
                },
                html! { <When at={a.allocated_at.clone()} /> },
                html! {
                    if can_return && a.status == AllocationStatus::Active {
                        { button(Step::Return, Variant::Quiet, "Request return") }
                    } else if can_confirm && a.status == AllocationStatus::ReturnRequested {
                        { button(Step::ConfirmReturn, Variant::Secondary, "Confirm return") }
                    }
                },
            ],
        }
    };
    let list = show(
        &allocations.load,
        "Loading allocations",
        "Allocations could not be loaded",
        &allocations.reload,
        |page| {
            if page.items.is_empty() {
                return html! {
                    <Empty title="No allocations yet.">{ "A block appears here when the registry approves a request." }</Empty>
                };
            }
            html! {
                <DataTable
                    caption={format!("Allocations ({})", page.total)}
                    note={range_note(page)} heading={paged.heading.clone()}
                    columns={vec![
                        Column::new("Address block"), Column::new("Status"), Column::new("Organization"),
                        Column::new("ARIN"), Column::new("Allocated"), Column::quiet("Actions"),
                    ]}
                    rows={page.items.iter().map(row).collect::<Vec<_>>()}
                />
            }
        },
    );
    let onclose = {
        let (asking, retrying) = (asking.setter(), retrying.setter());
        Callback::from(move |()| {
            asking.set(None);
            retrying.set(None);
        })
    };
    let onchanged = {
        let (patch, reload) = (allocations.patch.clone(), allocations.reload.clone());
        let onclose = onclose.clone();
        Callback::from(move |now: Allocation| {
            patch.apply(move |page| {
                if let Some(shown) = page.items.iter_mut().find(|a| a.id == now.id) {
                    *shown = now;
                }
            });
            reload.emit(());
            onclose.emit(());
        })
    };
    html! {
        <>
            <PageHead
                title="Allocations" lead="Address blocks the registry has given out, newest first."
                onrefresh={allocations.reload.clone()} refreshing={allocations.loading}
            />
            if let Some(change) = limited {
                <LimitNote {change} />
            }
            { paged.pager("Last") }
            { list }
            { paged.end_pager() }
            if let Some(allocation) = &*retrying {
                <RetryDialog
                    id={allocation.id.clone()} prefix={allocation.prefix.clone()} onclose={onclose.clone()}
                    onchanged={onchanged.clone()} onoutdated={allocations.reload.clone()}
                />
            }
            if let Some((step, allocation)) = &*asking {
                <StepDialog
                    step={*step} allocation={allocation.clone()}
                    organization={names.get(&allocation.organization_id)}
                    {onclose} {onchanged} onoutdated={allocations.reload.clone()}
                />
            }
        </>
    }
}

#[derive(Properties, PartialEq)]
struct StepDialogProps {
    step: Step,
    allocation: Allocation,
    organization: AttrValue,
    onclose: Callback<()>,
    onchanged: Callback<Allocation>,
    onoutdated: Callback<()>,
}

#[component]
fn StepDialog(p: &StepDialogProps) -> Html {
    let api = use_session().api;
    let reason = use_state(String::new);
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let a = &p.allocation;
    let step = p.step;
    let onconfirm = {
        let (action, reason, prefix) = (action.clone(), reason.clone(), a.prefix.clone());
        let (id, onchanged, onoutdated) = (a.id.clone(), p.onchanged.clone(), p.onoutdated.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        Callback::from(move |()| {
            let reason = text(&reason);
            if step == Step::Return && reason.is_none() {
                errors.set(vec![FieldError::new(
                    "return-reason",
                    "Say why the block is no longer needed",
                )]);
                attempt.set(*attempt + 1);
                return;
            }
            errors.set(Vec::new());
            let said = match step {
                Step::Return => {
                    format!("Return of {prefix} requested. The registry confirms it next.")
                }
                Step::ConfirmReturn => format!("{prefix} returned."),
            };
            let (api, id) = (api.clone(), id.clone());
            let (onchanged, onoutdated, announce) =
                (onchanged.clone(), onoutdated.clone(), announce.clone());
            action.run(
                async move {
                    match step {
                        Step::Return => api.request_return(&id, &reason.unwrap_or_default()).await,
                        Step::ConfirmReturn => api.confirm_return(&id).await,
                    }
                },
                move |now| {
                    onchanged.emit(now);
                    announce.emit(said.into());
                },
                move || onoutdated.emit(()),
            );
        })
    };
    let subject = Some(AttrValue::from(a.prefix.clone()));
    let onclose = p.onclose.clone();
    match step {
        Step::Return => {
            let oninput = {
                let reason = reason.setter();
                Callback::from(move |v| reason.set(v))
            };
            html! {
                <Confirm
                    id="request-return" {subject} title="Give this block back?" confirm="Request return"
                    keep="Keep block" {action} {onconfirm} {onclose}
                >
                    <p>
                        { format!("The registry must confirm before the block leaves {}. Delete its subnets and child supernets, and stop using its addresses first. You cannot withdraw the request here.", p.organization) }
                    </p>
                    <ErrorSummary errors={(*errors).clone()} attempt={*attempt} />
                    <TextArea
                        id="return-reason" label="Reason" maxlength={NOTES_MAX} value={(*reason).clone()} {oninput}
                        hint="Kept in the audit record" error={error_for(&errors, "return-reason")}
                    />
                </Confirm>
            }
        }
        Step::ConfirmReturn => html! {
            <Confirm
                id="confirm-return" {subject} title="Confirm the return?" confirm="Confirm return"
                keep="Not yet" danger={true} {action} {onconfirm} {onclose}
            >
                <p>
                    { format!("{} loses this block, and its addresses can be given to someone else. This cannot be undone.", p.organization) }
                </p>
                if let Some(reason) = a.return_reason.clone().filter(|r| !r.is_empty()) {
                    <p><span class="text-muted">{ "Reason given: " }</span>{ reason }</p>
                }
                if let Some(note) = arin_after_return(a) {
                    <p>{ note }</p>
                }
            </Confirm>
        },
    }
}

#[derive(Properties, PartialEq)]
struct RetryDialogProps {
    id: String,
    prefix: AttrValue,
    onclose: Callback<()>,
    onchanged: Callback<Allocation>,
    onoutdated: Callback<()>,
}

/// Asks before an ARIN retry, which can register a block twice. The user must
/// decide on the current state, so the dialog loads the allocation when it
/// opens, and again on the click: the user may have been away to check ARIN's
/// records while the worker tried once more. If anything has changed, or the
/// outcome of the retry is unclear, it shows the new state and offers no
/// retry: the user has to close it and start again from the list.
///
/// A small window remains. A change after the second read, but before the
/// server reads the row for the retry, goes unnoticed, because the server
/// compares with its own read and not with what the user saw. Closing it takes
/// an API that accepts the state the user decided on.
#[component]
fn RetryDialog(p: &RetryDialogProps) -> Html {
    let api = use_session().api;
    let now = use_resource(
        p.id.clone(),
        |api, id| async move { api.allocation(&id).await },
    );
    let action = use_action();
    let announce = use_announce();
    // Found on the click: this is no longer what the user decided on.
    let changed = use_state(|| false);
    let over = *changed || action.error.as_ref().is_some_and(is_unclear);
    // Data from before a reload must not be decided on.
    let load = if now.loading {
        Load::Loading
    } else {
        now.load.clone()
    };
    let decided_on = load.ready().filter(|a| !over && can_retry_arin(a)).cloned();
    let ready = decided_on.is_some();
    let onsubmit = {
        let (action, id, prefix) = (action.clone(), p.id.clone(), p.prefix.clone());
        let (onchanged, onoutdated) = (p.onchanged.clone(), p.onoutdated.clone());
        let (reload, patch, changed) = (now.reload.clone(), now.patch.clone(), changed.setter());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let Some(seen) = decided_on.clone() else {
                return;
            };
            let (api, id, reload) = (api.clone(), id.clone(), reload.clone());
            let (onchanged, onoutdated) = (onchanged.clone(), onoutdated.clone());
            let (announce, patch, changed) = (announce.clone(), patch.clone(), changed.clone());
            let refresh_list = onoutdated.clone();
            let said = format!("ARIN retry for {prefix} queued.");
            action.run(
                async move {
                    let result = retry_if_unchanged(&api, &id, &seen).await;
                    if result.as_ref().is_err_and(is_unclear) {
                        reload.emit(());
                        refresh_list.emit(());
                    }
                    result
                },
                move |outcome| match outcome {
                    Retry::Queued(now) => {
                        onchanged.emit(now);
                        announce.emit(said.into());
                    }
                    Retry::Changed(now) => {
                        patch.apply(move |shown| *shown = now);
                        changed.set(true);
                        onoutdated.emit(());
                    }
                },
                // Done above, where a 500 counts too.
                || (),
            );
        })
    };
    let state = show(
        &load,
        "Reading the current state",
        "The current state could not be read",
        &now.reload,
        |a| {
            html! {
                <>
                    if ready {
                        { retry_warning(a) }
                    } else if !over {
                        <p>{ "There is nothing to retry for this block any more." }</p>
                    }
                    <div class={classes!("border-l-4", "pl-3", if ready { "border-danger" } else { "border-line" })}>
                        if !ready {
                            <p class="font-semibold">{ "Current state" }</p>
                            <p class="mb-2">{ "Block: " }<AllocationState status={a.status.clone()} /></p>
                            { "ARIN: " }
                        }
                        <ArinState
                            status={a.arin_status.clone()} attempts={a.arin_attempts}
                            last_error={a.arin_last_error.clone().map(AttrValue::from)}
                        />
                    </div>
                    if over && can_retry_arin(a) {
                        <p>{ "To try again, read the state above, close this and choose Retry ARIN in the list." }</p>
                    }
                </>
            }
        },
    );
    let first_time = load
        .ready()
        .is_some_and(|a| ready && a.arin_net_handle.is_none());
    let title = match &action.error {
        Some(ApiError::Unconfirmed | ApiError::Http { status: 500, .. }) => {
            "The retry may not have arrived"
        }
        None if over => "ARIN was not asked again",
        Some(_) if over => "ARIN was not asked again",
        _ => "Try ARIN again?",
    };
    html! {
        // Keyed, so that focus moves into the dialog again when the button
        // that had it goes away.
        <Dialog
            key={over.to_string()} id="retry-arin" subject={p.prefix.clone()} {title}
            onclose={p.onclose.clone()} busy={action.busy}
        >
            <form novalidate={true} class="space-y-4" {onsubmit}>
                if *changed {
                    <p role="alert" class="rounded border border-warning bg-warning-soft px-3 py-2 text-ink">
                        { "This block changed after you opened the dialog, so no retry was sent." }
                    </p>
                } else if over {
                    <Problem error={action.error.clone()} />
                }
                { state }
                if !over {
                    <Problem error={action.error.clone()} />
                }
                <DialogActions>
                    <Button disabled={action.busy} onclick={p.onclose.reform(|_| ())}>
                        { if over { "Close" } else { "Do not retry" } }
                    </Button>
                    if ready {
                        <Button
                            submit={true} busy={action.busy}
                            variant={if first_time { Variant::Danger } else { Variant::Primary }}
                        >
                            { "Retry ARIN" }
                        </Button>
                    }
                </DialogActions>
            </form>
        </Dialog>
    }
}

enum Retry {
    Queued(Allocation),
    /// Nothing was sent. This is the state now.
    Changed(Allocation),
}

/// Sends the retry only if the allocation is still as the user saw it.
async fn retry_if_unchanged(api: &Api, id: &str, seen: &Allocation) -> Result<Retry, ApiError> {
    let now = api.allocation(id).await?;
    if now != *seen {
        return Ok(Retry::Changed(now));
    }
    api.retry_arin(id).await.map(Retry::Queued)
}

/// Whether the state must be read again before another decision. A 500 can
/// come after the server has queued the retry.
fn is_unclear(e: &ApiError) -> bool {
    e.is_outdated() || matches!(e, ApiError::Http { status: 500, .. })
}

fn retry_warning(a: &Allocation) -> Html {
    match &a.arin_net_handle {
        Some(handle) => html! {
            <p>{ format!("ARIN is asked again to remove {handle}. The count of automatic tries starts over.") }</p>
        },
        None => html! {
            <>
                <p class="font-semibold">
                    { "First check in ARIN's records that this block is not registered. If it is, a retry can register it a second time." }
                </p>
                <p>{ "The registration is sent again and the count of automatic tries starts over." }</p>
            </>
        },
    }
}

/// Whether a retry can do anything. A returned block that ARIN never
/// registered has nothing left to remove, and must not be registered again.
fn can_retry_arin(a: &Allocation) -> bool {
    a.arin_status == ArinStatus::Failed
        && (a.status != AllocationStatus::Returned || a.arin_net_handle.is_some())
}

/// What confirming a return does to the ARIN record.
fn arin_after_return(a: &Allocation) -> Option<String> {
    match (&a.arin_status, &a.arin_net_handle) {
        (ArinStatus::Registered, Some(handle)) => {
            Some(format!("ARIN is then asked to remove {handle}."))
        }
        (ArinStatus::Registered, None) => {
            Some("ARIN is then asked to remove the registration.".into())
        }
        // The server sends no further registration for a returned block.
        (ArinStatus::Pending | ArinStatus::Failed, None) => Some(
            "Its ARIN registration is unfinished and is not sent again after the return. An earlier try may have reached ARIN, so check ARIN's records afterwards.".into(),
        ),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn example() -> Allocation {
        let path = "tests/fixtures/api/allocations.json";
        let page: crate::api::types::Page<Allocation> =
            serde_json::from_str(&std::fs::read_to_string(path).expect(path)).expect(path);
        page.items[0].clone()
    }

    #[test]
    fn a_returned_block_is_retried_only_to_remove_it() {
        let mut a = example();
        a.arin_net_handle = None;
        a.arin_status = ArinStatus::Failed;
        a.status = AllocationStatus::ReturnRequested;
        assert!(can_retry_arin(&a));
        a.status = AllocationStatus::Returned;
        assert!(!can_retry_arin(&a));
        a.arin_net_handle = Some("NET-1".into());
        assert!(can_retry_arin(&a));
        a.arin_status = ArinStatus::Pending;
        assert!(!can_retry_arin(&a));
    }

    #[test]
    fn return_says_what_happens_at_arin() {
        let mut a = example();
        assert_eq!(arin_after_return(&a), None);
        a.arin_status = ArinStatus::Pending;
        let note = arin_after_return(&a).expect("note");
        assert!(note.contains("unfinished") && note.contains("not sent again"));
        a.arin_status = ArinStatus::Registered;
        a.arin_net_handle = Some("NET-1".into());
        assert_eq!(
            arin_after_return(&a).as_deref(),
            Some("ARIN is then asked to remove NET-1.")
        );
    }
}
