//! JSON models, matching the Go row types. Tested against JSON captured from
//! the real handlers (`tests/fixtures/api`).
//!
//! Only fields a screen can use are here; others are ignored. All text comes
//! from users or other systems: show it as text, never as HTML.

use serde::{Deserialize, Deserializer, Serialize};

/// One page of a list. `total` counts every match, not just these items.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Page<T> {
    // Go sends null for a nil slice.
    #[serde(
        deserialize_with = "null_as_default",
        bound(deserialize = "T: Deserialize<'de>")
    )]
    pub items: Vec<T>,
    pub total: i64,
    pub limit: i64,
    pub offset: i64,
}

impl<T> Page<T> {
    /// Takes out rows that a change removed from this list.
    pub fn remove(&mut self, gone: impl Fn(&T) -> bool) {
        let before = self.items.len();
        self.items.retain(|item| !gone(item));
        self.total -= i64::try_from(before - self.items.len()).unwrap_or(0);
    }

    /// "Showing the first 200 of 731", when there are more matches than items.
    pub fn cut_off(&self) -> Option<String> {
        let shown = i64::try_from(self.items.len()).unwrap_or(i64::MAX);
        (self.offset == 0 && self.total > shown)
            .then(|| format!("Showing the first {shown} of {}", self.total))
    }
}

fn null_as_default<'de, D: Deserializer<'de>, T: Default + Deserialize<'de>>(
    d: D,
) -> Result<T, D::Error> {
    Option::deserialize(d).map(Option::unwrap_or_default)
}

/// For a list that older APIs leave out: null is empty, as in other lists,
/// and only a missing field stays `None`.
fn null_as_empty<'de, D: Deserializer<'de>>(d: D) -> Result<Option<Vec<String>>, D::Error> {
    null_as_default(d).map(Some)
}

/// `GET /auth/me`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Me {
    pub user: Option<MeUser>,
    // null for a user without any role.
    #[serde(default, deserialize_with = "null_as_default")]
    pub capabilities: Vec<String>,
    /// The patterns held without a scope limit. `None` if the API is too old
    /// to say.
    #[serde(default, deserialize_with = "null_as_empty")]
    pub unlimited_capabilities: Option<Vec<String>>,
    /// "local", "oidc", "console" or "api_token".
    #[serde(default)]
    pub auth_mode: String,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct MeUser {
    pub id: String,
    /// Empty when the account has no address on file.
    #[serde(default)]
    pub email: String,
}

/// A string enum that keeps values this build does not know, so one new
/// status on the server does not hide a whole list.
macro_rules! open_enum {
    ($(#[$meta:meta])* $name:ident { $($variant:ident = $text:literal),+ $(,)? }) => {
        $(#[$meta])*
        #[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
        #[serde(from = "String")]
        pub enum $name {
            $($variant,)+
            Unknown(String),
        }

        impl From<String> for $name {
            fn from(s: String) -> Self {
                match s.as_str() {
                    $($text => Self::$variant,)+
                    _ => Self::Unknown(s),
                }
            }
        }

        impl $name {
            pub fn as_str(&self) -> &str {
                match self {
                    $(Self::$variant => $text,)+
                    Self::Unknown(s) => s,
                }
            }
        }
    };
}

open_enum!(RequestStatus {
    PendingApproval = "pending_approval",
    Approved = "approved",
    Rejected = "rejected",
    Cancelled = "cancelled",
    Failed = "failed",
});

open_enum!(AllocationStatus {
    Active = "active",
    ReturnRequested = "return_requested",
    Returned = "returned",
});

open_enum!(
    /// Progress of the registration with ARIN.
    ArinStatus {
        None = "none",
        Pending = "pending",
        Registered = "registered",
        Failed = "failed",
        Removing = "removing",
        Removed = "removed",
    }
);

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Pool {
    pub id: String,
    pub name: String,
    pub slug: String,
    pub description: Option<String>,
    pub ip_family: i16,
    pub fabric_id: Option<String>,
    pub classification: Option<String>,
    pub min_prefix_length: i16,
    pub max_prefix_length: i16,
    pub default_supernet_purpose: Option<String>,
    pub arin_parent_net_handle: Option<String>,
    pub enabled: bool,
}

impl Pool {
    /// Whether the server would accept this pool for a request.
    pub fn accepts(&self, ip_family: i16, prefix_length: i16) -> bool {
        self.enabled
            && self.ip_family == ip_family
            && (self.min_prefix_length..=self.max_prefix_length).contains(&prefix_length)
    }
}

/// Every setting of a pool, as the create call takes it.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct PoolSettings {
    pub name: String,
    pub slug: String,
    pub description: Option<String>,
    /// Fixed once the pool exists; [`PoolPatch::between`] ignores it.
    pub ip_family: i16,
    pub fabric_id: Option<String>,
    pub classification: Option<String>,
    pub min_prefix_length: i16,
    pub max_prefix_length: i16,
    pub default_supernet_purpose: Option<String>,
    pub arin_parent_net_handle: Option<String>,
    pub enabled: bool,
}

impl From<Pool> for PoolSettings {
    fn from(p: Pool) -> Self {
        Self {
            name: p.name,
            slug: p.slug,
            description: p.description,
            ip_family: p.ip_family,
            fabric_id: p.fabric_id,
            classification: p.classification,
            min_prefix_length: p.min_prefix_length,
            max_prefix_length: p.max_prefix_length,
            default_supernet_purpose: p.default_supernet_purpose,
            arin_parent_net_handle: p.arin_parent_net_handle,
            enabled: p.enabled,
        }
    }
}

/// Changed fields only. A missing field is left alone, `null` clears it.
#[derive(Clone, Debug, Default, PartialEq, Serialize)]
pub struct PoolPatch {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub slug: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub description: Option<Option<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub fabric_id: Option<Option<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub classification: Option<Option<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub min_prefix_length: Option<i16>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max_prefix_length: Option<i16>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub default_supernet_purpose: Option<Option<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub arin_parent_net_handle: Option<Option<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
}

impl PoolPatch {
    pub fn between(old: &Pool, new: &PoolSettings) -> Self {
        fn changed<T: PartialEq + Clone>(old: &T, new: &T) -> Option<T> {
            (old != new).then(|| new.clone())
        }
        Self {
            name: changed(&old.name, &new.name),
            slug: changed(&old.slug, &new.slug),
            description: changed(&old.description, &new.description),
            fabric_id: changed(&old.fabric_id, &new.fabric_id),
            classification: changed(&old.classification, &new.classification),
            min_prefix_length: changed(&old.min_prefix_length, &new.min_prefix_length),
            max_prefix_length: changed(&old.max_prefix_length, &new.max_prefix_length),
            default_supernet_purpose: changed(
                &old.default_supernet_purpose,
                &new.default_supernet_purpose,
            ),
            arin_parent_net_handle: changed(
                &old.arin_parent_net_handle,
                &new.arin_parent_net_handle,
            ),
            enabled: changed(&old.enabled, &new.enabled),
        }
    }

    pub fn is_empty(&self) -> bool {
        *self == Self::default()
    }
}

/// A supernet that a pool allocates from.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct PoolSupernet {
    pub id: String,
    pub prefix: String,
    pub name: Option<String>,
}

/// A supernet that a pool could take. Fabric and VRF tell equal prefixes apart.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct AvailableSupernet {
    pub id: String,
    pub prefix: String,
    pub name: Option<String>,
    pub fabric_name: String,
    pub vrf_name: String,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct AddressRequest {
    pub id: String,
    pub organization_id: String,
    /// Who made it. Nobody may approve their own.
    #[serde(default)]
    pub requester_user_id: Option<String>,
    /// The pool the requester would like, if any.
    pub pool_id: Option<String>,
    pub ip_family: i16,
    pub prefix_length: i16,
    pub purpose: Option<String>,
    pub classification: Option<String>,
    pub justification: String,
    pub status: RequestStatus,
    pub submitted_at: String,
    pub decided_at: Option<String>,
    pub decision_notes: Option<String>,
    pub approved_pool_id: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct NewRequest {
    pub organization_id: String,
    pub ip_family: i16,
    pub prefix_length: i16,
    pub justification: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pool_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub purpose: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Allocation {
    pub id: String,
    pub request_id: String,
    pub organization_id: String,
    pub pool_id: String,
    /// The supernet to move out of the landing fabric.
    pub tenant_supernet_id: String,
    pub prefix: String,
    pub allocated_at: String,
    pub status: AllocationStatus,
    pub return_requested_at: Option<String>,
    pub return_reason: Option<String>,
    pub returned_at: Option<String>,
    pub arin_status: ArinStatus,
    pub arin_net_handle: Option<String>,
    pub arin_last_attempt_at: Option<String>,
    pub arin_last_error: Option<String>,
    pub arin_attempts: i32,
}

/// Answer to an approval.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Approval {
    pub request: AddressRequest,
    pub allocation: Allocation,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Organization {
    pub id: String,
    pub name: String,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Fabric {
    pub id: String,
    pub name: String,
    pub slug: String,
    /// Managed by the platform, such as the LIR landing fabric. Not a target
    /// for a move.
    pub is_system: bool,
}

#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Vrf {
    pub id: String,
    pub fabric_id: String,
    pub name: String,
    pub is_default: bool,
}

/// Where a supernet is after a move.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct MovedSupernet {
    pub id: String,
    pub fabric_id: String,
    pub vrf_id: String,
}
