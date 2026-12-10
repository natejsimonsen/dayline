// Everything the interface knows right now, shared by every module.
export const state = {
  publicView: false, // a view-only copy, for people outside the tailnet
  ways: [],          // of signing in: "google", "github", both or neither
  offline: false,
  feeds: [],
  groups: [],        // [{ id, name }], the ones with articles in them
  view: { kind: "unread", feed: 0, range: "", group: "", q: "" }, // range and group only apply to All
  page: "list",      // what's on screen: "list", "reader" or "inbox"
  items: [],
  selected: -1,
  more: false,
  newestId: 0,
  me: null,          // { id, owner, people, ways, address }, once signed in
  loading: 0,        // increases with each load; stale responses are dropped
  current: null,     // the open article
  listScroll: 0,
  cameFromList: false, // whether browser Back returns to our list
  updated: false,    // a new version of the app is waiting
  resumes: [],       // articles you've started, for Continue reading
};

// There's nobody to talk to until you invite someone.
export const together = () => !!state.me && state.me.people.length > 1;
