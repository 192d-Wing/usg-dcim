//! wren: the LIR web app (address space requests, allocations, pools).
//!
//! One build serves two places: standalone at `/lir/` on the DCIM origin and
//! embedded at `/t/lir/` behind usg-ops-console. See [`base`].

pub mod api;
pub mod app;
pub mod base;
pub mod components;
pub mod pages;
pub mod routes;
pub mod session;
