const NAMED_KEYSYMS: Record<string, number> = {
  Backspace: 0xff08,
  Tab: 0xff09,
  Enter: 0xff0d,
  Pause: 0xff13,
  ScrollLock: 0xff14,
  Escape: 0xff1b,
  Delete: 0xffff,
  Home: 0xff50,
  ArrowLeft: 0xff51,
  ArrowUp: 0xff52,
  ArrowRight: 0xff53,
  ArrowDown: 0xff54,
  PageUp: 0xff55,
  PageDown: 0xff56,
  End: 0xff57,
  Insert: 0xff63,
  ContextMenu: 0xff67,
  CapsLock: 0xffe5,
  Shift: 0xffe1,
  ShiftLeft: 0xffe1,
  ShiftRight: 0xffe2,
  Control: 0xffe3,
  ControlLeft: 0xffe3,
  ControlRight: 0xffe4,
  Meta: 0xffe7,
  MetaLeft: 0xffe7,
  MetaRight: 0xffe8,
  Alt: 0xffe9,
  AltLeft: 0xffe9,
  AltRight: 0xffea,
  F1: 0xffbe,
  F2: 0xffbf,
  F3: 0xffc0,
  F4: 0xffc1,
  F5: 0xffc2,
  F6: 0xffc3,
  F7: 0xffc4,
  F8: 0xffc5,
  F9: 0xffc6,
  F10: 0xffc7,
  F11: 0xffc8,
  F12: 0xffc9,
}

/**
 * Converts a browser KeyboardEvent key/code into an X11 KeySym for RFB KeyEvent.
 */
export function domKeyToX11Keysym(ev: Pick<KeyboardEvent, 'key' | 'code'>): number | null {
  if (ev.code && NAMED_KEYSYMS[ev.code] !== undefined && (ev.key === 'Shift' || ev.key === 'Control' || ev.key === 'Alt' || ev.key === 'Meta')) {
    return NAMED_KEYSYMS[ev.code]
  }
  if (NAMED_KEYSYMS[ev.key] !== undefined) {
    return NAMED_KEYSYMS[ev.key]
  }

  const chars = Array.from(ev.key || '')
  if (chars.length === 1) {
    const cp = chars[0].codePointAt(0)
    if (cp === undefined) return null
    if (cp >= 0x20 && cp <= 0x7e) {
      return cp
    }
    if (cp >= 0xa0) {
      return 0x01000000 | cp
    }
  }
  return null
}
