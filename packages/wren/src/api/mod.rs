//! Client for the LIR and DCIM APIs.
//!
//! [`client`] sends requests and owns the session rules (one refresh for many
//! 401s, no write sent twice). [`endpoints`] has one method per API call,
//! [`types`] the JSON models. Screens get an [`Api`] from
//! [`crate::session::use_session`] and load lists with [`use_resource`].

pub mod client;
mod endpoints;
mod error;
mod resource;
pub mod types;

pub use endpoints::{LIST_LIMIT, LOOKUP_LIMIT, is_uuid};
pub use error::ApiError;
pub use resource::{Action, Change, Load, Patch, Resource, use_action, use_resource};

/// The client as the app uses it.
pub type Api = std::rc::Rc<client::Client<crate::session::Browser>>;
