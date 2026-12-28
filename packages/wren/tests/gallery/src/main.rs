//! See Cargo.toml.

use console_sdk::hooks::{ConsoleProvider, ConsoleStatus, use_console_status, use_console_theme};
use futures::future::join_all;
use wren::api::types::{AllocationStatus, ArinStatus, NewRequest, RequestStatus};
use wren::api::{ApiError, Load, use_resource};
use wren::base::Base;
use wren::components::*;
use wren::session::{
    Phase, Session, SessionProvider, SessionScreen, use_session, use_session_state,
};
use yew::platform::spawn_local;
use yew::prelude::*;

const ID: &str = "0b9d6c1e-0000-4000-8000-000000000001";

fn main() {
    yew::Renderer::<Root>::new().render();
}

#[component]
fn Root() -> Html {
    let base = *use_memo((), |()| Base::from_document());
    html! {
        <ContextProvider<Base> context={base}>
            if base == Base::Embedded {
                <ConsoleProvider><Connected /></ConsoleProvider>
            } else {
                <SessionProvider><Gate /></SessionProvider>
            }
        </ContextProvider<Base>>
    }
}

#[component]
fn Connected() -> Html {
    use_console_theme();
    match use_console_status() {
        ConsoleStatus::Connected => html! { <SessionProvider><Gate /></SessionProvider> },
        _ => html! { <Loading label="Connecting" /> },
    }
}

#[component]
fn Gate() -> Html {
    let phase = use_session_state().phase;
    html! {
        <main id="main" tabindex="-1" class="space-y-6 px-4 py-5">
            if let Phase::Ready(session) = phase {
                <ContextProvider<Session> context={session}>
                    <Announcer>
                        <h1 class="text-xl font-semibold">{ "Gallery" }</h1>
                        <Calls />
                        <Marks />
                        <Buttons />
                        <Form />
                        <Table />
                        <States />
                    </Announcer>
                </ContextProvider<Session>>
            } else {
                <SessionScreen />
            }
        </main>
    }
}

/// Results show as text for the browser test to read.
#[component]
fn Calls() -> Html {
    let api = use_session().api;
    let result = use_state(String::new);
    let error = use_state(|| None::<ApiError>);
    let many = {
        let (api, result) = (api.clone(), result.clone());
        move |_| {
            let (api, result) = (api.clone(), result.clone());
            spawn_local(async move {
                let all = join_all((0..6).map(|_| api.fabrics())).await;
                let good = all.iter().filter(|r| r.is_ok()).count();
                result.set(format!("{good} of 6 loaded"));
            });
        }
    };
    let write = {
        let (result, error) = (result.clone(), error.clone());
        move |_| {
            let (api, result, error) = (api.clone(), result.clone(), error.clone());
            error.set(None);
            spawn_local(async move {
                let request = NewRequest {
                    organization_id: ID.into(),
                    ip_family: 4,
                    prefix_length: 28,
                    justification: "Lab".into(),
                    pool_id: None,
                    purpose: None,
                };
                match api.submit_request(&request).await {
                    Ok(r) => result.set(format!("submitted {}", r.status.as_str())),
                    Err(e) => error.set(Some(e)),
                }
            });
        }
    };
    let requests = use_resource((), |api, ()| async move { api.requests(None, 0).await });
    let reload = requests.reload.clone();
    html! {
        <section>
            <h2 class="font-semibold">{ "Calls" }</h2>
            <Button onclick={many}>{ "Load six" }</Button>
            <Button onclick={write}>{ "Submit" }</Button>
            <Button onclick={move |_| reload.emit(())}>{ "Reload" }</Button>
            <p id="result">{ &*result }</p>
            <Problem error={(*error).clone()} />
            <div id="requests">
                { match &requests.load {
                    Load::Loading => html! { <Loading label="Loading requests" /> },
                    Load::Failed(e) => html! {
                        <ErrorState title="Requests could not be loaded" error={e.clone()} onretry={requests.reload.clone()} />
                    },
                    Load::Ready(page) => html! {
                        <DataTable
                            caption={format!("Requests ({})", page.total)}
                            note={page.cut_off()}
                            columns={vec![Column::new("Size"), Column::new("Status"), Column::new("Reason")]}
                            rows={page.items.iter().map(|r| Row {
                                key: r.id.clone(),
                                cells: vec![
                                    html! { block_size(r.ip_family, r.prefix_length).unwrap_or_default() },
                                    html! { <RequestState status={r.status.clone()} /> },
                                    html! { &r.justification },
                                ],
                            }).collect::<Vec<_>>()}
                        />
                    },
                } }
            </div>
        </section>
    }
}

#[component]
fn Marks() -> Html {
    let requests = [
        "pending_approval",
        "approved",
        "rejected",
        "cancelled",
        "failed",
        "on_hold",
    ];
    let allocations = ["active", "return_requested", "returned", "on_hold"];
    let arin = [
        "none",
        "pending",
        "registered",
        "removing",
        "removed",
        "on_hold",
    ];
    html! {
        <section id="marks" class="space-y-2">
            <h2 class="font-semibold">{ "Marks" }</h2>
            <p><Prefix value="198.51.100.0/28" /></p>
            <p><Prefix value="2001:db8::/48" large={true} /></p>
            <p>{ for requests.map(|s| html! { <RequestState status={RequestStatus::from(s.to_owned())} /> }) }</p>
            <p>{ for allocations.map(|s| html! { <AllocationState status={AllocationStatus::from(s.to_owned())} /> }) }</p>
            <p>{ for arin.map(|s| html! { <ArinState status={ArinStatus::from(s.to_owned())} /> }) }</p>
            <div>
                <ArinState
                    status={ArinStatus::Failed}
                    attempts={3}
                    last_error="Put \"https://reg.example.test/net?apikey=PLANTED\": timeout"
                />
            </div>
            <p><Badge tone={Tone::Warning} label="Check" /> <When at="2026-12-01T10:00:00Z" /></p>
        </section>
    }
}

#[component]
fn Buttons() -> Html {
    html! {
        <section class="flex flex-wrap gap-2">
            <Button variant={Variant::Primary}>{ "Primary" }</Button>
            <Button>{ "Secondary" }</Button>
            <Button variant={Variant::Quiet} about="request for /28">{ "Quiet" }</Button>
            <Button variant={Variant::Danger}>{ "Danger" }</Button>
            <Button variant={Variant::Primary} busy={true}>{ "Busy" }</Button>
            <Button disabled={true}>{ "Disabled" }</Button>
        </section>
    }
}

#[component]
fn Form() -> Html {
    let reason = use_state(String::new);
    let length = use_state(String::new);
    let family = use_state(String::new);
    let public = use_state(|| false);
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let announce = use_announce();
    let onsubmit = {
        let (reason, length, family) = (reason.clone(), length.clone(), family.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let mut found = Vec::new();
            if family.is_empty() {
                found.push(FieldError::new("family", "Choose an address family"));
            }
            if length.parse::<u8>().is_err() {
                found.push(FieldError::new(
                    "length",
                    "Enter a prefix length, such as 28",
                ));
            }
            if reason.trim().is_empty() {
                found.push(FieldError::new("reason", "Enter a reason"));
            }
            if found.is_empty() {
                announce.emit("Request submitted".into());
            } else {
                attempt.set(*attempt + 1);
            }
            errors.set(found);
        })
    };
    let set = |state: &UseStateHandle<String>| {
        let state = state.setter();
        Callback::from(move |v| state.set(v))
    };
    let onpublic = {
        let public = public.setter();
        Callback::from(move |v| public.set(v))
    };
    html! {
        <form id="form" novalidate={true} {onsubmit} class="max-w-md space-y-4">
            <ErrorSummary errors={(*errors).clone()} attempt={*attempt} />
            <SelectField
                id="family" label="Address family" value={(*family).clone()} none="Choose a family"
                choices={vec![Choice::new("4", "IPv4"), Choice::new("6", "IPv6")]}
                onchange={set(&family)} error={error_for(&errors, "family")}
            />
            <TextField
                id="length" label="Prefix length" kind={InputKind::Number} value={(*length).clone()}
                oninput={set(&length)} hint="From 20 to 29" error={error_for(&errors, "length")}
            />
            <TextArea
                id="reason" label="Reason" value={(*reason).clone()} oninput={set(&reason)}
                error={error_for(&errors, "reason")}
            />
            <TextField
                id="handle" label="ARIN net handle" kind={InputKind::Code} optional={true}
                value="" oninput={|_| ()}
            />
            <CheckboxField id="public" label="Register with ARIN" checked={*public} onchange={onpublic} hint="Public blocks only" />
            <Button submit={true} variant={Variant::Primary}>{ "Submit form" }</Button>
        </form>
    }
}

/// Rows with a dialog that can remove them, so the opener disappears.
#[component]
fn Table() -> Html {
    let rows = use_state(|| vec!["198.51.100.0/28", "198.51.100.16/28"]);
    let asking = use_state(|| None::<&'static str>);
    let busy = use_state(|| false);
    let announce = use_announce();
    let onclose = {
        let asking = asking.setter();
        Callback::from(move |()| asking.set(None))
    };
    let table = html! {
        <DataTable
            caption={format!("Allocations ({})", rows.len())}
            columns={vec![Column::new("Prefix"), Column::new("State"), Column::quiet("Actions")]}
            rows={rows.iter().map(|&prefix| {
                let asking = asking.setter();
                Row {
                    key: prefix.to_owned(),
                    cells: vec![
                        html! { <Prefix value={prefix} /> },
                        html! { <AllocationState status={AllocationStatus::Active} /> },
                        html! {
                            <Button variant={Variant::Quiet} about={prefix} onclick={move |_| asking.set(Some(prefix))}>
                                { "Return" }
                            </Button>
                        },
                    ],
                }
            }).collect::<Vec<_>>()}
        />
    };
    let dialog = asking.map(|prefix| {
        let remove = {
            let (rows, asking, announce) = (rows.clone(), asking.setter(), announce.clone());
            move |_| {
                rows.set(rows.iter().copied().filter(|r| *r != prefix).collect());
                asking.set(None);
                announce.emit(format!("{prefix} returned").into());
            }
        };
        let toggle = {
            let busy = busy.clone();
            Callback::from(move |v| busy.set(v))
        };
        let cancel = onclose.reform(|_: MouseEvent| ());
        html! {
            <Dialog id="return" title="Return allocation" onclose={onclose.clone()} busy={*busy}>
                <p><Prefix value={prefix} /></p>
                <CheckboxField id="working" label="Working" checked={*busy} onchange={toggle} />
                <DialogActions>
                    <Button autofocus={true} onclick={cancel}>{ "Keep" }</Button>
                    <Button variant={Variant::Danger} onclick={remove}>{ "Return allocation" }</Button>
                </DialogActions>
            </Dialog>
        }
    });
    html! { <section id="table">{ table }if let Some(dialog) = dialog { { dialog } }</section> }
}

#[component]
fn States() -> Html {
    let error = ApiError::MissingCapability("lir:pools:read".into());
    html! {
        <section class="space-y-4">
            <Empty title="No requests yet.">{ "Request space to start." }</Empty>
            <ErrorState title="Pools could not be loaded" {error} />
            <Problem error={Some(ApiError::Unconfirmed)} />
            <Loading label="Loading pools" />
        </section>
    }
}
