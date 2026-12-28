//! Sending requests, and what happens when the session expires.
//!
//! - One refresh runs at a time. Every request that gets a 401 meanwhile
//!   waits for it, and a 401 for a credential that was already replaced does
//!   not start another.
//! - A read is sent once more after a refresh. A write never is: the caller
//!   gets [`ApiError::SessionRenewed`] and the user submits again.
//! - The session is over only when `/auth/me` itself answers 401. A single
//!   service refusing a good session is an error, not a sign-out; otherwise
//!   the sign-in page would send the user straight back, forever.

use super::error::ApiError;
use super::types::{Organization, Page};
use futures::FutureExt;
use futures::future::{LocalBoxFuture, Shared};
use serde::de::DeserializeOwned;
use std::cell::{Cell, RefCell};
use std::rc::Rc;

pub const ME: &str = "/api/v1/auth/me";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Method {
    Get,
    Post,
    Patch,
    Delete,
}

impl Method {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Get => "GET",
            Self::Post => "POST",
            Self::Patch => "PATCH",
            Self::Delete => "DELETE",
        }
    }

    pub fn is_write(self) -> bool {
        self != Self::Get
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Request {
    pub method: Method,
    /// Starts with `/api/v1/`.
    pub path: String,
    /// JSON.
    pub body: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Reply {
    pub status: u16,
    pub body: String,
}

/// The request got no answer.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct NoAnswer;

/// What a transport reports about a refresh.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Renewal {
    Renewed,
    Refused,
    /// The refresh could not be tried; the session may still be good.
    Unavailable,
}

/// How requests reach the server and how the session is renewed. The app has
/// one implementation per mode; tests use a fake.
// The app is single-threaded, so the futures need no `Send` bound.
#[allow(async_fn_in_trait)]
pub trait Transport: 'static {
    /// Identifies the current credential: it changes when the credential does.
    /// `None` means signed out.
    fn credential(&self) -> Option<String>;

    /// Whether the credential is known to have expired.
    fn expired(&self) -> bool {
        false
    }

    /// Sends exactly once.
    async fn send(&self, credential: &str, request: &Request) -> Result<Reply, NoAnswer>;

    async fn renew(&self, credential: &str) -> Renewal;
}

/// Result of a refresh, after checking what a refusal means.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Outcome {
    Renewed,
    /// Not renewed, but the session still works.
    StillGood,
    Ended,
    Unavailable,
}

type Flight = Shared<LocalBoxFuture<'static, Outcome>>;

pub struct Client<T> {
    transport: Rc<T>,
    flight: RefCell<Option<Flight>>,
    ended: Cell<bool>,
    on_end: Box<dyn Fn()>,
    pub(super) organizations: RefCell<Option<Rc<Page<Organization>>>>,
}

impl<T: Transport> Client<T> {
    /// `on_end` runs once, when the session turns out to be over.
    pub fn new(transport: T, on_end: impl Fn() + 'static) -> Self {
        Self {
            transport: Rc::new(transport),
            flight: RefCell::default(),
            ended: Cell::new(false),
            on_end: Box::new(on_end),
            organizations: RefCell::default(),
        }
    }

    pub fn transport(&self) -> &T {
        &self.transport
    }

    /// Stops all further requests.
    pub fn end(&self) -> ApiError {
        if !self.ended.replace(true) {
            (self.on_end)();
        }
        ApiError::SessionEnded
    }

    /// Allows requests again, for "Try again" on the session-ended screen.
    pub fn resume(&self) {
        self.ended.set(false);
    }

    pub(super) async fn json<R: DeserializeOwned>(&self, request: Request) -> Result<R, ApiError> {
        let write = request.method.is_write();
        let reply = self.request(request).await?;
        serde_json::from_str(&reply.body).map_err(|_| {
            if write {
                ApiError::Unconfirmed
            } else {
                ApiError::Unreadable
            }
        })
    }

    pub(super) async fn empty(&self, request: Request) -> Result<(), ApiError> {
        self.request(request).await.map(drop)
    }

    async fn request(&self, request: Request) -> Result<Reply, ApiError> {
        let write = request.method.is_write();
        if self.ended.get() {
            return Err(ApiError::SessionEnded);
        }
        // Saves the user a second submit when the refusal is certain.
        if write && self.transport.expired() && self.renew().await == Outcome::Ended {
            return Err(self.end());
        }
        let (credential, reply) = self.send(&request).await?;
        if reply.status != 401 {
            return accept(reply, write);
        }
        // Someone else may have replaced the credential since it was sent.
        if self.transport.credential().as_ref() == Some(&credential) {
            match self.renew().await {
                Outcome::Renewed => {}
                Outcome::StillGood => return accept(reply, write),
                Outcome::Ended => return Err(self.end()),
                Outcome::Unavailable => return Err(ApiError::Offline),
            }
        }
        if write {
            return Err(ApiError::SessionRenewed);
        }
        let (credential, reply) = self.send(&request).await?;
        if reply.status == 401 && probe(&*self.transport, &credential).await == Outcome::Ended {
            return Err(self.end());
        }
        accept(reply, write)
    }

    async fn send(&self, request: &Request) -> Result<(String, Reply), ApiError> {
        let Some(credential) = self.transport.credential().filter(|_| !self.ended.get()) else {
            return Err(self.end());
        };
        match self.transport.send(&credential, request).await {
            Ok(reply) => Ok((credential, reply)),
            Err(NoAnswer) if request.method.is_write() => Err(ApiError::Unconfirmed),
            Err(NoAnswer) => Err(ApiError::Offline),
        }
    }

    /// Joins the refresh that is running, or starts one.
    async fn renew(&self) -> Outcome {
        let running = self.flight.borrow().clone();
        let flight = running.unwrap_or_else(|| {
            let transport = self.transport.clone();
            let flight = async move {
                let Some(credential) = transport.credential() else {
                    return Outcome::Ended;
                };
                match transport.renew(&credential).await {
                    Renewal::Renewed => Outcome::Renewed,
                    Renewal::Unavailable => Outcome::Unavailable,
                    Renewal::Refused => probe(&*transport, &credential).await,
                }
            }
            .boxed_local()
            .shared();
            *self.flight.borrow_mut() = Some(flight.clone());
            flight
        });
        let outcome = flight.clone().await;
        // Only the refresh just awaited; a later one may have started.
        self.flight
            .borrow_mut()
            .take_if(|current| current.ptr_eq(&flight));
        outcome
    }
}

/// Asks the service that owns the session whether it is still good.
async fn probe<T: Transport>(transport: &T, credential: &str) -> Outcome {
    let me = Request {
        method: Method::Get,
        path: ME.to_owned(),
        body: None,
    };
    match transport.send(credential, &me).await {
        Ok(reply) if reply.status == 401 => Outcome::Ended,
        Ok(reply) if reply.status < 500 => Outcome::StillGood,
        _ => Outcome::Unavailable,
    }
}

fn accept(reply: Reply, write: bool) -> Result<Reply, ApiError> {
    match reply.status {
        200..=299 => Ok(reply),
        // A proxy gave up; the service behind it may have finished the work.
        502 | 504 if write => Err(ApiError::Unconfirmed),
        status => Err(ApiError::from_reply(status, &reply.body)),
    }
}
