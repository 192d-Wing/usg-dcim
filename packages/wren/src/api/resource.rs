//! Loading data for a screen, and sending changes from it.

use super::{Api, ApiError};
use crate::session::use_session;
use futures::future::LocalBoxFuture;
use std::cell::Cell;
use std::future::Future;
use std::rc::Rc;
use yew::prelude::*;

#[derive(Clone, Debug, PartialEq)]
pub enum Load<T> {
    Loading,
    Ready(T),
    Failed(ApiError),
}

impl<T> Load<T> {
    pub fn ready(&self) -> Option<&T> {
        match self {
            Self::Ready(data) => Some(data),
            _ => None,
        }
    }
}

pub struct Resource<T> {
    pub load: Load<T>,
    /// An answer is on its way, for the first time or again.
    pub loading: bool,
    /// Loads again. Shown data stays until the new answer arrives; an error
    /// gives way to the loading state. Safe to call from an old render, such
    /// as after a write.
    pub reload: Callback<()>,
    /// Changes the shown data at once, for example with the row a write
    /// returned. Follow it with `reload`.
    pub patch: Patch<T>,
}

/// One change to a value of type `T`.
pub type Change<T> = Box<dyn FnOnce(&mut T)>;

/// See [`Resource::patch`].
pub struct Patch<T>(Rc<dyn Fn(Change<T>)>);

impl<T> Clone for Patch<T> {
    fn clone(&self) -> Self {
        Self(self.0.clone())
    }
}

impl<T> Patch<T> {
    pub fn new(apply: impl Fn(Change<T>) + 'static) -> Self {
        Self(Rc::new(apply))
    }

    pub fn apply(&self, change: impl FnOnce(&mut T) + 'static) {
        (self.0)(Box::new(change));
    }
}

/// Runs `fetch` on mount, when `deps` change and on `reload`. An answer that
/// arrives after a newer load started is dropped.
///
/// ```ignore
/// let pools = use_resource((), |api, ()| async move { api.pools().await });
/// ```
#[hook]
pub fn use_resource<T, D, F, Fut>(deps: D, fetch: F) -> Resource<T>
where
    T: Clone + 'static,
    D: Clone + PartialEq + 'static,
    F: Fn(Api, D) -> Fut + 'static,
    Fut: Future<Output = Result<T, ApiError>> + 'static,
{
    let api = use_session().api;
    // Kept with the deps it answers, so old data never shows for new deps.
    // In a cell, so that callbacks from old renders change the current data.
    let slot = use_mut_ref(|| None::<(D, Load<T>)>);
    let update = use_force_update();
    let round = use_state(|| 0_u32);
    // The deps and round of the last answer.
    let answered = use_mut_ref(|| None::<(D, u32)>);
    {
        let (slot, answered) = (slot.clone(), answered.clone());
        let update = update.clone();
        use_effect_with((deps.clone(), *round), move |(deps, round)| {
            if matches!(&*slot.borrow(), Some((_, Load::Failed(_)))) {
                update.force_update();
            }
            slot.borrow_mut()
                .take_if(|(_, load)| matches!(load, Load::Failed(_)));
            let current = Rc::new(Cell::new(true));
            let answer = fetch(api, deps.clone());
            let (deps, round, still) = (deps.clone(), *round, current.clone());
            yew::platform::spawn_local(async move {
                let load = match answer.await {
                    Ok(data) => Load::Ready(data),
                    // The session screen replaces this one.
                    Err(ApiError::SessionEnded) => return,
                    Err(e) => Load::Failed(e),
                };
                if still.get() {
                    *slot.borrow_mut() = Some((deps.clone(), load));
                    *answered.borrow_mut() = Some((deps, round));
                    update.force_update();
                }
            });
            move || current.set(false)
        });
    }
    let rounds = use_mut_ref(|| 0_u32);
    let reload = {
        let round = round.setter();
        use_callback((), move |(), ()| {
            *rounds.borrow_mut() += 1;
            round.set(*rounds.borrow());
        })
    };
    let patch = {
        let slot = slot.clone();
        Patch::new(move |change| {
            if let Some((_, Load::Ready(data))) = &mut *slot.borrow_mut() {
                change(data);
            }
            update.force_update();
        })
    };
    let load = match &*slot.borrow() {
        Some((for_deps, load)) if *for_deps == deps => load.clone(),
        _ => Load::Loading,
    };
    Resource {
        load,
        loading: *answered.borrow() != Some((deps, *round)),
        reload,
        patch,
    }
}

/// One change that the user can start, and how it went. It runs once at a
/// time, whatever the user clicks.
#[derive(Clone)]
pub struct Action {
    pub busy: bool,
    pub error: Option<ApiError>,
    state: UseStateSetter<(bool, Option<ApiError>)>,
    running: Rc<Cell<bool>>,
}

impl Action {
    /// Sends `call`. `done` gets its result. After a failure, `outdated` runs
    /// if the shown data may no longer be true.
    pub fn run<T: 'static>(
        &self,
        call: impl Future<Output = Result<T, ApiError>> + 'static,
        done: impl FnOnce(T) + 'static,
        outdated: impl FnOnce() + 'static,
    ) {
        let call = async move {
            let data = call.await?;
            Ok(Box::new(move || done(data)) as Then)
        };
        self.start(Box::pin(call), Box::new(outdated));
    }

    /// The part that is the same for every change. Kept free of type
    /// parameters, so that the app has it only once.
    fn start(&self, call: LocalBoxFuture<'static, Result<Then, ApiError>>, outdated: Then) {
        if self.running.replace(true) {
            return;
        }
        self.state.set((true, None));
        let (state, running) = (self.state.clone(), self.running.clone());
        yew::platform::spawn_local(async move {
            let result = call.await;
            running.set(false);
            match result {
                Ok(done) => {
                    state.set((false, None));
                    done();
                }
                Err(e) => {
                    if e.is_outdated() {
                        outdated();
                    }
                    state.set((false, Some(e)));
                }
            }
        });
    }
}

/// What to do after a change.
type Then = Box<dyn FnOnce()>;

impl PartialEq for Action {
    fn eq(&self, other: &Self) -> bool {
        self.busy == other.busy && self.error == other.error
    }
}

#[hook]
pub fn use_action() -> Action {
    let state = use_state(|| (false, None));
    let running = use_memo((), |()| Cell::new(false));
    Action {
        busy: state.0,
        error: state.1.clone(),
        state: state.setter(),
        running,
    }
}
