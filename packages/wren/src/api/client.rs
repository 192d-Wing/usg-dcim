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
//! - Embedded, every write is preceded by a question who is signed in, and is
//!   not sent if that is someone else. No caller can skip it.

use super::error::ApiError;
use super::types::{Me, Organization, Page};
use futures::FutureExt;
use futures::future::{LocalBoxFuture, Shared};
use serde::de::DeserializeOwned;
use std::cell::{Cell, RefCell};
use std::rc::Rc;

pub const ME: &str = "/api/v1/auth/me";
/// `auth_mode` of a user the console vouches for.
pub const CONSOLE: &str = "console";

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

    /// Whether another user can take over without this app being told. The
    /// client then asks who is signed in before every write.
    fn user_can_change(&self) -> bool {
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
    /// Renewed, but for someone else.
    Replaced,
    Unavailable,
}

/// Why the client stopped sending requests.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum End {
    /// Nobody is signed in any more.
    Over,
    /// Someone else is. Nothing loaded so far is meant for them.
    Replaced,
}

type Flight = Shared<LocalBoxFuture<'static, Outcome>>;

pub struct Client<T> {
    transport: Rc<T>,
    flight: RefCell<Option<Flight>>,
    ended: Cell<bool>,
    on_end: Box<dyn Fn(End)>,
    /// Id of the user the screens were loaded for; empty if they have none.
    /// `None` before the first answer.
    user: Rc<RefCell<Option<String>>>,
    pub(super) organizations: RefCell<Option<Rc<Page<Organization>>>>,
}

impl<T: Transport> Client<T> {
    /// `on_end` runs once, when the session turns out to be over or to belong
    /// to someone else.
    pub fn new(transport: T, on_end: impl Fn(End) + 'static) -> Self {
        Self {
            transport: Rc::new(transport),
            flight: RefCell::default(),
            ended: Cell::new(false),
            on_end: Box::new(on_end),
            user: Rc::default(),
            organizations: RefCell::default(),
        }
    }

    pub fn transport(&self) -> &T {
        &self.transport
    }

    /// Stops all further requests.
    pub fn end(&self) -> ApiError {
        self.stop(End::Over)
    }

    fn stop(&self, why: End) -> ApiError {
        if !self.ended.replace(true) {
            (self.on_end)(why);
        }
        ApiError::SessionEnded
    }

    /// Takes the answer of [`Client::me`] as the user the screens are for.
    /// False, and all further requests stop, if they are for someone else.
    pub fn accept_user(&self, me: &Me) -> bool {
        let id = user_id(me);
        if self
            .user
            .borrow()
            .as_deref()
            .is_some_and(|known| known != id)
        {
            self.stop(End::Replaced);
            return false;
        }
        *self.user.borrow_mut() = Some(id.to_owned());
        true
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
        if write {
            self.confirm_user().await?;
        }
        self.exchange(request).await
    }

    /// Asks who is signed in, every time, and fails unless it is the user on
    /// screen. Embedded, the console signs each request for whoever is signed
    /// in there now, so a write could otherwise be recorded as a decision of
    /// someone who never saw it. The user can still change between the answer
    /// and the write.
    // Supports NIST 800-53 AU-10. Access (AC-3) is enforced by the API.
    async fn confirm_user(&self) -> Result<(), ApiError> {
        if !self.transport.user_can_change() {
            return Ok(());
        }
        let reply = self.exchange(who()).await.map_err(|e| match e {
            // The write was not sent, so its outcome is not in doubt.
            ApiError::Http { status: 500.., .. } => ApiError::Offline,
            e => e,
        })?;
        let me: Me = serde_json::from_str(&reply.body).map_err(|_| ApiError::Unreadable)?;
        if same_user(self.user.borrow().as_deref(), &me) {
            Ok(())
        } else {
            Err(self.stop(End::Replaced))
        }
    }

    async fn exchange(&self, request: Request) -> Result<Reply, ApiError> {
        let write = request.method.is_write();
        // Saves the user a second submit when the refusal is certain.
        if write && self.transport.expired() {
            match self.renew().await {
                Outcome::Ended => return Err(self.end()),
                Outcome::Replaced => return Err(self.stop(End::Replaced)),
                Outcome::Renewed | Outcome::StillGood | Outcome::Unavailable => {}
            }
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
                Outcome::Replaced => return Err(self.stop(End::Replaced)),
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
            let (transport, user) = (self.transport.clone(), self.user.clone());
            let flight = async move {
                let Some(credential) = transport.credential() else {
                    return Outcome::Ended;
                };
                match transport.renew(&credential).await {
                    Renewal::Renewed => {
                        let known = user.borrow().clone();
                        after_renewal(&*transport, known.as_deref()).await
                    }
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

/// A console session may have been renewed for someone else. The requests that
/// wait for it must then not be repeated: their answers would go on the
/// previous user's screens. A check that fails changes nothing.
async fn after_renewal<T: Transport>(transport: &T, known: Option<&str>) -> Outcome {
    let (true, Some(_), Some(credential)) =
        (transport.user_can_change(), known, transport.credential())
    else {
        return Outcome::Renewed;
    };
    match transport.send(&credential, &who()).await {
        Ok(reply) if reply.status == 200 => match serde_json::from_str::<Me>(&reply.body) {
            Ok(me) if !same_user(known, &me) => Outcome::Replaced,
            _ => Outcome::Renewed,
        },
        _ => Outcome::Renewed,
    }
}

fn who() -> Request {
    Request {
        method: Method::Get,
        path: ME.to_owned(),
        body: None,
    }
}

fn user_id(me: &Me) -> &str {
    me.user.as_ref().map_or("", |u| &u.id)
}

/// Whether a console session is still that of the known user. Someone without
/// an id is nobody's match, not even their own.
fn same_user(known: Option<&str>, me: &Me) -> bool {
    let id = user_id(me);
    me.auth_mode == CONSOLE && !id.is_empty() && known == Some(id)
}

/// Asks the service that owns the session whether it is still good.
async fn probe<T: Transport>(transport: &T, credential: &str) -> Outcome {
    match transport.send(credential, &who()).await {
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
