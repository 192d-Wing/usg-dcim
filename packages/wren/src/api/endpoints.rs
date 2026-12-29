//! One method per API call. Capabilities are enforced by the server.

use super::client::{Client, ME, Method, Request, Transport};
use super::error::ApiError;
use super::types::{
    AddressRequest, Allocation, AllocationStatus, Approval, AvailableSupernet, Fabric, Me,
    MovedSupernet, NewRequest, Organization, Page, Pool, PoolPatch, PoolSettings, PoolSupernet,
    RequestStatus, Vrf,
};
use crate::session::encode_component;
use serde::Serialize;
use serde_json::{Value, json};
use std::rc::Rc;

/// Rows asked for in lists that grow: requests, allocations, supernets.
pub const LIST_LIMIT: u16 = 200;
/// Rows asked for in lists that are searched while the user types.
pub const SEARCH_LIMIT: u16 = 20;
/// Rows asked for in lists used for lookups. The server's maximum.
pub const LOOKUP_LIMIT: u16 = 500;

fn get(path: String) -> Request {
    Request {
        method: Method::Get,
        path,
        body: None,
    }
}

fn write(method: Method, path: String, body: Option<&impl Serialize>) -> Request {
    Request {
        method,
        path,
        // Our own types: strings, numbers and booleans always serialize.
        body: body.map(|b| serde_json::to_string(b).expect("plain JSON")),
    }
}

const NO_BODY: Option<&Value> = None;

/// Ids go into paths, and some come from the address bar. Anything but a
/// plain UUID cannot exist, and must not reach another endpoint.
fn uuid(id: &str) -> Result<&str, ApiError> {
    is_uuid(id).then_some(id).ok_or_else(ApiError::not_found)
}

/// Whether `id` is a UUID in the usual form with hyphens.
pub fn is_uuid(id: &str) -> bool {
    id.len() == 36
        && id.bytes().enumerate().all(|(i, b)| match i {
            8 | 13 | 18 | 23 => b == b'-',
            _ => b.is_ascii_hexdigit(),
        })
}

impl<T: Transport> Client<T> {
    pub async fn me(&self) -> Result<Me, ApiError> {
        self.json(get(ME.to_owned())).await
    }

    // Pools

    pub async fn pools(&self) -> Result<Page<Pool>, ApiError> {
        self.json(get(format!("/api/v1/lir/pools?limit={LOOKUP_LIMIT}")))
            .await
    }

    pub async fn pool(&self, id: &str) -> Result<Pool, ApiError> {
        self.json(get(format!("/api/v1/lir/pools/{}", uuid(id)?)))
            .await
    }

    pub async fn create_pool(&self, pool: &PoolSettings) -> Result<Pool, ApiError> {
        let path = "/api/v1/lir/pools".to_owned();
        self.json(write(Method::Post, path, Some(pool))).await
    }

    pub async fn update_pool(&self, id: &str, patch: &PoolPatch) -> Result<Pool, ApiError> {
        let path = format!("/api/v1/lir/pools/{}", uuid(id)?);
        self.json(write(Method::Patch, path, Some(patch))).await
    }

    pub async fn delete_pool(&self, id: &str) -> Result<(), ApiError> {
        let path = format!("/api/v1/lir/pools/{}", uuid(id)?);
        self.empty(write(Method::Delete, path, NO_BODY)).await
    }

    /// `offset` is the number of rows to skip, here and below.
    pub async fn pool_supernets(
        &self,
        pool: &str,
        offset: i64,
    ) -> Result<Page<PoolSupernet>, ApiError> {
        let kind = format!("pools/{}/supernets", uuid(pool)?);
        self.json(get(list(&kind, None, offset))).await
    }

    /// The first supernets that the pool could take, of those whose prefix,
    /// name or fabric contains `search`.
    pub async fn available_supernets(
        &self,
        pool: &str,
        search: &str,
    ) -> Result<Page<AvailableSupernet>, ApiError> {
        let pool = uuid(pool)?;
        let search = match search {
            "" => String::new(),
            text => format!("q={}&", encode_component(text)),
        };
        self.json(get(format!(
            "/api/v1/lir/pools/{pool}/available-supernets?{search}page=1&page_size={SEARCH_LIMIT}"
        )))
        .await
    }

    pub async fn attach_supernet(&self, pool: &str, supernet: &str) -> Result<(), ApiError> {
        let path = format!("/api/v1/lir/pools/{}/supernets", uuid(pool)?);
        let body = json!({ "supernet_id": supernet });
        self.empty(write(Method::Post, path, Some(&body))).await
    }

    pub async fn detach_supernet(&self, pool: &str, supernet: &str) -> Result<(), ApiError> {
        let (pool, supernet) = (uuid(pool)?, uuid(supernet)?);
        let path = format!("/api/v1/lir/pools/{pool}/supernets/{supernet}");
        self.empty(write(Method::Delete, path, NO_BODY)).await
    }

    // Requests

    pub async fn requests(
        &self,
        status: Option<RequestStatus>,
        offset: i64,
    ) -> Result<Page<AddressRequest>, ApiError> {
        let path = list(
            "requests",
            status.as_ref().map(RequestStatus::as_str),
            offset,
        );
        self.json(get(path)).await
    }

    /// How many requests wait for a decision.
    pub async fn pending_count(&self) -> Result<i64, ApiError> {
        let path = "/api/v1/lir/requests?status=pending_approval&limit=1".to_owned();
        let page: Page<AddressRequest> = self.json(get(path)).await?;
        Ok(page.total)
    }

    pub async fn submit_request(&self, request: &NewRequest) -> Result<AddressRequest, ApiError> {
        let path = "/api/v1/lir/requests".to_owned();
        self.json(write(Method::Post, path, Some(request))).await
    }

    pub async fn cancel_request(
        &self,
        id: &str,
        notes: Option<&str>,
    ) -> Result<AddressRequest, ApiError> {
        let path = format!("/api/v1/lir/requests/{}/cancel", uuid(id)?);
        let body = notes.map(|notes| json!({ "notes": notes }));
        self.json(write(Method::Post, path, body.as_ref())).await
    }

    /// `pool` overrides the requester's choice. One of the two must exist.
    pub async fn approve_request(
        &self,
        id: &str,
        pool: Option<&str>,
        notes: Option<&str>,
    ) -> Result<Approval, ApiError> {
        let path = format!("/api/v1/lir/requests/{}/approve", uuid(id)?);
        let body = json!({ "approved_pool_id": pool, "notes": notes });
        self.json(write(Method::Post, path, Some(&body))).await
    }

    pub async fn reject_request(&self, id: &str, reason: &str) -> Result<AddressRequest, ApiError> {
        let path = format!("/api/v1/lir/requests/{}/reject", uuid(id)?);
        let body = json!({ "reason": reason });
        self.json(write(Method::Post, path, Some(&body))).await
    }

    // Allocations

    pub async fn allocations(
        &self,
        status: Option<AllocationStatus>,
        offset: i64,
    ) -> Result<Page<Allocation>, ApiError> {
        let path = list(
            "allocations",
            status.as_ref().map(AllocationStatus::as_str),
            offset,
        );
        self.json(get(path)).await
    }

    pub async fn allocation(&self, id: &str) -> Result<Allocation, ApiError> {
        let path = format!("/api/v1/lir/allocations/{}", uuid(id)?);
        self.json(get(path)).await
    }

    pub async fn request_return(&self, id: &str, reason: &str) -> Result<Allocation, ApiError> {
        let path = format!("/api/v1/lir/allocations/{}/return-request", uuid(id)?);
        let body = json!({ "reason": reason });
        self.json(write(Method::Post, path, Some(&body))).await
    }

    pub async fn confirm_return(&self, id: &str) -> Result<Allocation, ApiError> {
        let path = format!("/api/v1/lir/allocations/{}/return-confirm", uuid(id)?);
        self.json(write(Method::Post, path, NO_BODY)).await
    }

    pub async fn retry_arin(&self, id: &str) -> Result<Allocation, ApiError> {
        let path = format!("/api/v1/lir/allocations/{}/arin/retry", uuid(id)?);
        self.json(write(Method::Post, path, NO_BODY)).await
    }

    /// `supernet` is [`Allocation::tenant_supernet_id`].
    pub async fn move_supernet(
        &self,
        supernet: &str,
        fabric: &str,
        vrf: &str,
    ) -> Result<MovedSupernet, ApiError> {
        let path = format!("/api/v1/ipam/supernets/{}/move", uuid(supernet)?);
        let body = json!({ "fabric_id": fabric, "vrf_id": vrf });
        self.json(write(Method::Post, path, Some(&body))).await
    }

    // Lookups

    /// Loaded once per session: names change rarely and every screen needs them.
    pub async fn organizations(&self) -> Result<Rc<Page<Organization>>, ApiError> {
        if let Some(known) = self.organizations.borrow().clone() {
            return Ok(known);
        }
        let path = format!("/api/v1/organizations?page_size={LOOKUP_LIMIT}");
        let loaded: Rc<Page<Organization>> = Rc::new(self.json(get(path)).await?);
        *self.organizations.borrow_mut() = Some(loaded.clone());
        Ok(loaded)
    }

    pub async fn fabrics(&self) -> Result<Page<Fabric>, ApiError> {
        self.json(get(format!("/api/v1/ipam/fabrics?page_size={LIST_LIMIT}")))
            .await
    }

    pub async fn vrfs(&self, fabric: &str) -> Result<Page<Vrf>, ApiError> {
        let fabric = uuid(fabric)?;
        self.json(get(format!(
            "/api/v1/ipam/vrfs?fabric_id={fabric}&page_size={LIST_LIMIT}"
        )))
        .await
    }
}

fn list(kind: &str, status: Option<&str>, offset: i64) -> String {
    let status = status
        .map(|s| format!("status={}&", encode_component(s)))
        .unwrap_or_default();
    let skip = if offset > 0 {
        format!("&offset={offset}")
    } else {
        String::new()
    };
    format!("/api/v1/lir/{kind}?{status}limit={LIST_LIMIT}{skip}")
}
