//! The screens. Each loads its own data and asks before changes that cannot
//! be taken back.

mod allocations;
mod approvals;
mod paging;
mod parts;
mod pending;
mod pool;
mod pool_form;
mod pools;
mod request;
mod requests;
mod source_block;
mod unassigned;

pub use allocations::Allocations;
pub use approvals::Approvals;
pub use pending::{PendingCount, PendingProvider, use_pending};
pub use pool::PoolPage;
pub use pools::Pools;
pub use request::RequestSpace;
pub use requests::Requests;
pub use unassigned::Unassigned;
