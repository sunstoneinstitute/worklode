// What the reply links read (WL-REQ-1943): project keys and the server URL,
// read once per session.
export type Links = { keys: string[]; serverURL: string }

declare module 'claude-code' {
  interface PluginState {
    'lode-pane': { links: Links }
  }
}
