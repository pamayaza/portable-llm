// Package browser opens the chat page in a browser. When a profile folder is
// asked for and Chrome, Brave or Chromium is installed, that browser is started
// with the profile inside the pack, so that what the chat page stores in the
// browser (the list of conversations) is kept on the USB stick and travels
// with it. Edge is never used for this: it signs a new profile in with the
// Windows account of the PC and copies that person's data onto the stick. A
// profile that already holds an account is not used either (see CheckProfile).
// Otherwise the page opens in the system's default browser.
package browser
