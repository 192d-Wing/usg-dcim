//! My requests: every request of the user's organizations.

use super::paging::{range_note, use_paged};
use super::parts::{Clip, NOTES_MAX, PageHead, Wanted, none, show, text, use_names};
use super::use_pending;
use crate::api::types::{AddressRequest, RequestStatus};
use crate::api::use_action;
use crate::components::{
    Button, Column, Confirm, DataTable, Empty, RequestState, Row, TextArea, Variant, When,
    use_announce,
};
use crate::routes::{AppLink, Route};
use crate::session::use_session;
use yew::prelude::*;

#[component]
pub fn Requests() -> Html {
    let session = use_session();
    let can_cancel = session.can("lir:requests:cancel");
    let paged = use_paged((), |api, (), offset| async move {
        api.requests(None, offset).await
    });
    let requests = &paged.list;
    let names = use_names();
    let cancelling = use_state(|| None::<AddressRequest>);

    let row = |r: &AddressRequest| {
        let cancel = (can_cancel && r.status == RequestStatus::PendingApproval).then(|| {
            let (cancelling, target) = (cancelling.setter(), r.clone());
            let about = format!("request for /{}", r.prefix_length);
            html! {
                <Button variant={Variant::Quiet} {about} onclick={move |_| cancelling.set(Some(target.clone()))}>
                    { "Cancel" }
                </Button>
            }
        });
        Row {
            key: r.id.clone(),
            cells: vec![
                html! { <Wanted ip_family={r.ip_family} prefix_length={r.prefix_length} /> },
                html! { <RequestState status={r.status.clone()} /> },
                html! { names.get(&r.organization_id) },
                html! { <When at={r.submitted_at.clone()} /> },
                html! { <Clip text={r.justification.clone()} what="reason" /> },
                html! {
                    <>
                        if let Some(at) = r.decided_at.clone() {
                            <When {at} />
                        } else {
                            { none("Not decided") }
                        }
                        if let Some(notes) = r.decision_notes.clone().filter(|n| !n.is_empty()) {
                            <span class="mt-1 block"><Clip text={notes} what="decision notes" /></span>
                        }
                    </>
                },
                html! { if let Some(cancel) = cancel { { cancel } } },
            ],
        }
    };
    let list = show(
        &requests.load,
        "Loading requests",
        "Requests could not be loaded",
        &requests.reload,
        |page| {
            if page.items.is_empty() {
                return html! {
                    <Empty title="No requests yet.">
                        if Route::Request.permitted(|c| session.can(c)) {
                            <AppLink to={Route::Request} class="text-accent underline hover:text-accent-hover">
                                { "Request space" }
                            </AppLink>
                        }
                    </Empty>
                };
            }
            html! {
                <DataTable
                    caption={format!("Requests ({})", page.total)}
                    note={range_note(page)} heading={paged.heading.clone()}
                    columns={vec![
                        Column::new("Size"), Column::new("Status"), Column::new("Organization"),
                        Column::new("Sent"), Column::new("Reason"), Column::new("Decision"),
                        Column::quiet("Actions"),
                    ]}
                    rows={page.items.iter().map(row).collect::<Vec<_>>()}
                />
            }
        },
    );
    let onclose = {
        let cancelling = cancelling.setter();
        Callback::from(move |()| cancelling.set(None))
    };
    let oncancelled = {
        let (patch, reload, onclose) = (
            requests.patch.clone(),
            requests.reload.clone(),
            onclose.clone(),
        );
        Callback::from(move |now: AddressRequest| {
            patch.apply(move |page| {
                if let Some(shown) = page.items.iter_mut().find(|r| r.id == now.id) {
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
                title="My requests" lead="Space your organizations have asked for, newest first."
                onrefresh={requests.reload.clone()} refreshing={requests.loading}
            />
            { paged.pager("Last") }
            { list }
            { paged.end_pager() }
            if let Some(request) = &*cancelling {
                <CancelDialog
                    request={request.clone()} {onclose} {oncancelled} onoutdated={requests.reload.clone()}
                />
            }
        </>
    }
}

#[derive(Properties, PartialEq)]
struct CancelDialogProps {
    request: AddressRequest,
    onclose: Callback<()>,
    oncancelled: Callback<AddressRequest>,
    onoutdated: Callback<()>,
}

#[component]
fn CancelDialog(p: &CancelDialogProps) -> Html {
    let api = use_session().api;
    let notes = use_state(String::new);
    let action = use_action();
    let announce = use_announce();
    let pending = use_pending();
    let onconfirm = {
        let (action, notes) = (action.clone(), notes.clone());
        let (id, length) = (p.request.id.clone(), p.request.prefix_length);
        let (oncancelled, onoutdated) = (p.oncancelled.clone(), p.onoutdated.clone());
        Callback::from(move |()| {
            let (api, id, notes) = (api.clone(), id.clone(), text(&notes));
            let (oncancelled, announce) = (oncancelled.clone(), announce.clone());
            let pending = pending.update.clone();
            let onoutdated = onoutdated.clone();
            action.run(
                async move { api.cancel_request(&id, notes.as_deref()).await },
                move |now| {
                    oncancelled.emit(now);
                    pending.emit(None);
                    announce.emit(format!("Request for /{length} cancelled.").into());
                },
                move || onoutdated.emit(()),
            );
        })
    };
    let oninput = {
        let notes = notes.setter();
        Callback::from(move |v| notes.set(v))
    };
    html! {
        <Confirm
            id="cancel-request" subject={format!("/{}", p.request.prefix_length)}
            title="Cancel this request?" confirm="Cancel request" keep="Keep request" danger={true}
            {action} {onconfirm} onclose={p.onclose.clone()}
        >
            <p>{ "The registry will not decide it any more. To get the space later, send a new request." }</p>
            <TextArea
                id="cancel-notes" label="Notes" maxlength={NOTES_MAX} optional={true} rows={2} value={(*notes).clone()}
                hint="The registry can read them" {oninput}
            />
        </Confirm>
    }
}
