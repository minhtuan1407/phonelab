'use strict';

// Loaded only for a MAC-authenticated home visit or a public login page.
// The private key stays in this browser profile, including when Wi-Fi changes.
(async () => {
  if (location.origin !== 'https://camera.lab.example.org') return;
  const pair = document.querySelector('meta[name="camera-browser"]').content === 'pair';
  let submitted = false;
  document.getElementById('login-form')?.addEventListener('submit', () => {
    submitted = true;
  }, {capture: true, once: true});
  const encode = bytes => btoa(String.fromCharCode(...new Uint8Array(bytes)));
  const db = await new Promise((resolve, reject) => {
    const req = indexedDB.open('camera-device', 1);
    req.onupgradeneeded = () => req.result.createObjectStore('keys');
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
  const read = () => new Promise((resolve, reject) => {
    const req = db.transaction('keys').objectStore('keys').get('browser');
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
  let keys = await read();
  if (!keys && pair) {
    const generated = await crypto.subtle.generateKey(
      {name: 'ECDSA', namedCurve: 'P-256'}, false, ['sign', 'verify']);
    await new Promise((resolve, reject) => {
      const tx = db.transaction('keys', 'readwrite');
      // A simultaneous first visit in a second tab may have won the race.
      tx.objectStore('keys').add(generated, 'browser');
      tx.oncomplete = resolve;
      tx.onabort = () => tx.error?.name === 'ConstraintError' ? resolve() : reject(tx.error);
    });
    keys = await read();
  }
  db.close();
  if (!keys || keys.privateKey.extractable) return;
  const key = encode(await crypto.subtle.exportKey('spki', keys.publicKey));
  const post = async (action, body) => {
    const result = await fetch('/api/browser/' + action, {
      method: 'POST', credentials: 'same-origin', redirect: 'error', cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-Camera-Request': '1'},
      body: JSON.stringify(body),
    });
    if (!result.ok) throw new Error('Device sign-in unavailable');
    return result;
  };
  if (pair) {
    await post('pair', {key});
    return;
  }
  const {challenge} = await (await post('challenge', {key})).json();
  if (!/^camera-v1:camera\.lab\.example\.org:[a-zA-Z0-9_-]{43}$/.test(challenge)) return;
  const signature = encode(await crypto.subtle.sign(
    {name: 'ECDSA', hash: 'SHA-256'}, keys.privateKey, new TextEncoder().encode(challenge)));
  if (submitted) return;
  await post('resume', {key, challenge, signature});
  location.replace('/');
})().catch(() => {
  // No saved key, private storage unavailable or enrollment expired.
  // The existing password form and local camera continue to work.
});
