//! The JSON models against what the Go handlers really send. The files in
//! `fixtures/api` are written by `fixtures/capture.sh`; do not edit them.
#![cfg(not(target_arch = "wasm32"))]

use serde::de::DeserializeOwned;
use serde_json::{Value, json};
use wren::api::ApiError;
use wren::api::types::*;

fn text(name: &str) -> String {
    let path = format!(
        "{}/tests/fixtures/api/{name}.json",
        env!("CARGO_MANIFEST_DIR")
    );
    std::fs::read_to_string(&path).expect(&path)
}

fn read<T: DeserializeOwned>(name: &str) -> T {
    serde_json::from_str(&text(name)).unwrap_or_else(|e| panic!("{name}: {e}"))
}

#[test]
fn pools() {
    let page: Page<Pool> = read("pools");
    assert_eq!((page.total, page.limit, page.offset), (2, 500, 0));
    assert_eq!(page.cut_off(), None);
    let [v4, v6] = &page.items[..] else {
        panic!("two pools")
    };
    assert_eq!(v4.name, "NIPR v4");
    assert_eq!(
        v4.arin_parent_net_handle.as_deref(),
        Some("NET-198-51-100-0-1")
    );
    assert!(v4.accepts(4, 20) && v4.accepts(4, 29));
    assert!(!v4.accepts(4, 30) && !v4.accepts(6, 24));
    assert_eq!(v6.description, None);
    assert_eq!(v6.fabric_id, None);
    assert!(!v6.accepts(6, 64), "disabled");
    assert_eq!(&read::<Pool>("pool"), v6);

    let supernets: Page<PoolSupernet> = read("pool_supernets");
    assert_eq!(supernets.items[0].prefix, "198.51.100.0/24");
    assert_eq!(supernets.items[0].name, None);
}

#[test]
fn available_supernets() {
    let page: Page<AvailableSupernet> = read("available_supernets");
    assert_eq!((page.total, page.limit, page.offset), (57, 20, 0));
    let [campus, lab] = &page.items[..] else {
        panic!("two supernets")
    };
    assert_eq!(campus.prefix, "2001:db8::/32");
    assert_eq!(campus.name, None);
    assert_eq!(
        (campus.fabric_name.as_str(), campus.vrf_name.as_str()),
        ("Campus", "main")
    );
    assert_eq!(
        (lab.name.as_deref(), lab.fabric_name.as_str()),
        (Some("Spare"), "Lab")
    );

    // Without them, equal prefixes would look the same.
    for field in ["fabric_name", "vrf_name"] {
        let mut item =
            serde_json::from_str::<Value>(&text("available_supernets")).expect("JSON")["items"][0]
                .take();
        item.as_object_mut().expect("an object").remove(field);
        assert!(
            serde_json::from_value::<AvailableSupernet>(item).is_err(),
            "{field}"
        );
    }
}

#[test]
fn requests_with_a_status_from_the_future() {
    let page: Page<AddressRequest> = read("requests");
    let states: Vec<_> = page.items.iter().map(|r| r.status.clone()).collect();
    assert_eq!(
        states,
        [
            RequestStatus::PendingApproval,
            RequestStatus::Rejected,
            RequestStatus::Unknown("on_hold".into())
        ]
    );
    assert_eq!(states[2].as_str(), "on_hold");
    assert_eq!(
        page.cut_off().as_deref(),
        Some("Showing the first 3 of 731")
    );
    assert_eq!(page.items[0].pool_id, None);
    assert_eq!(page.items[0].decided_at, None);
    // Markup arrives as text and stays text.
    assert!(page.items[0].justification.contains("<script>"));
    assert_eq!(
        page.items[1].decision_notes.as_deref(),
        Some("Use the lab pool")
    );

    let cancelled: AddressRequest = read("request_cancelled");
    assert_eq!(cancelled.status, RequestStatus::Cancelled);
}

#[test]
fn allocations() {
    let page: Page<Allocation> = read("allocations");
    let [plain, failed, returning] = &page.items[..] else {
        panic!("three allocations")
    };
    assert_eq!(plain.status, AllocationStatus::Active);
    assert_eq!(plain.arin_status, ArinStatus::None);
    assert_eq!(plain.arin_net_handle, None);
    assert_eq!(failed.arin_status, ArinStatus::Failed);
    assert_eq!(failed.arin_attempts, 3);
    assert_eq!(failed.arin_last_error.as_deref(), Some("reg-rws: 503"));
    assert_eq!(returning.status, AllocationStatus::ReturnRequested);
    assert_eq!(returning.return_reason.as_deref(), Some("No longer needed"));

    let state = |name| {
        let a: Allocation = read(name);
        (a.status, a.arin_status)
    };
    assert_eq!(
        state("allocation_retried"),
        (AllocationStatus::Active, ArinStatus::Pending)
    );
    assert_eq!(
        state("allocation_return_requested"),
        (AllocationStatus::ReturnRequested, ArinStatus::None)
    );
    assert_eq!(
        state("allocation_returned"),
        (AllocationStatus::Returned, ArinStatus::Removing)
    );

    let approval: Approval = read("approve");
    assert_eq!(approval.request.status, RequestStatus::Approved);
    assert_eq!(approval.allocation.prefix, "10.0.0.0/24");
}

#[test]
fn lookups() {
    let orgs: Page<Organization> = read("organizations");
    assert_eq!(orgs.items[0].name, "192d Wing");
    // What a user sees who is limited to no organization.
    assert!(text("organizations_none").contains(r#""items":[]"#));
    let none: Page<Organization> = read("organizations_none");
    assert_eq!((none.items.len(), none.total), (0, 0));
    // A Go nil slice arrives as null.
    let null = r#"{"items":null,"total":0,"limit":500,"offset":0}"#;
    assert_eq!(
        serde_json::from_str::<Page<Organization>>(null).unwrap(),
        none
    );

    let fabrics: Page<Fabric> = read("fabrics");
    let system: Vec<_> = fabrics.items.iter().map(|f| f.is_system).collect();
    assert_eq!(system, [false, true]);
    let vrfs: Page<Vrf> = read("vrfs");
    assert!(
        vrfs.items
            .iter()
            .any(|v| v.is_default && v.name == "default")
    );
    let moved: MovedSupernet = read("move");
    assert_eq!(moved.fabric_id, vrfs.items[0].fabric_id);
}

#[test]
fn me() {
    let me: Me = read("me_local");
    assert_eq!(me.auth_mode, "local");
    assert_eq!(me.capabilities, ["ipam:subnets:read", "lir:*:read"]);
    assert_eq!(me.user.expect("user").email, "op@example.test");
    assert_eq!(read::<Me>("me_console").auth_mode, "console");
    assert!(text("me_no_capabilities").contains(r#""capabilities":null"#));
    assert_eq!(read::<Me>("me_no_capabilities").capabilities, [""; 0]);
}

#[test]
fn me_unlimited_capabilities() {
    let unlimited = |name| read::<Me>(name).unlimited_capabilities;
    assert_eq!(unlimited("me_console"), Some(vec!["*".into()]));
    assert_eq!(
        unlimited("me_limited"),
        Some(vec!["ipam:subnets:read".into()])
    );
    assert_eq!(read::<Me>("me_limited").capabilities.len(), 2);
    assert_eq!(unlimited("me_no_capabilities"), Some(vec![]));

    // An older API does not send the field. That is not the same as none.
    let parse = |json| serde_json::from_str::<Me>(json).expect(json);
    let old = parse(r#"{"user":null,"capabilities":["*"],"auth_mode":"local"}"#);
    assert_eq!(old.unlimited_capabilities, None);
    let null = parse(r#"{"user":null,"capabilities":["*"],"unlimited_capabilities":null}"#);
    assert_eq!(null.unlimited_capabilities, Some(vec![]));
}

#[test]
fn errors() {
    let error = |status, name| ApiError::from_reply(status, &text(name));
    assert_eq!(
        error(403, "error_missing_capability"),
        ApiError::MissingCapability("lir:pools:read".into())
    );
    for (status, name, want) in [
        (404, "error_not_found", "lir pool not found"),
        (
            409,
            "error_conflict",
            "request is not in pending_approval; cannot cancel",
        ),
        (422, "error_validation", "reason is required"),
        (401, "error_expired", "invalid bearer token"),
        (403, "error_missing_csrf", "missing X-DCIM-CSRF header"),
        (
            403,
            "error_out_of_scope",
            "supernet's owner organization is outside your scope for ipam:supernets:update",
        ),
    ] {
        let detail = Some(want.to_owned());
        assert_eq!(
            error(status, name),
            ApiError::Http { status, detail },
            "{name}"
        );
        assert_eq!(error(status, name).to_string(), want);
    }
}

#[test]
fn pool_patch_has_changed_fields_only() {
    let old: Pool = read::<Page<Pool>>("pools").items.remove(0);
    let same = PoolSettings::from(old.clone());
    assert!(PoolPatch::between(&old, &same).is_empty());

    let new = PoolSettings {
        name: "NIPR v4 east".into(),
        description: None,
        max_prefix_length: 30,
        enabled: false,
        ip_family: 6,
        ..same
    };
    let patch = PoolPatch::between(&old, &new);
    assert!(!patch.is_empty());
    let sent: Value = serde_json::to_value(&patch).expect("JSON");
    assert_eq!(
        sent,
        json!({"name": "NIPR v4 east", "description": null, "max_prefix_length": 30, "enabled": false})
    );
}
