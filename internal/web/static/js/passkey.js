(function () {
  function b64urlToBuf(b64url) {
    var pad = b64url.length % 4 === 0 ? '' : '='.repeat(4 - (b64url.length % 4));
    var b64 = b64url.replace(/-/g, '+').replace(/_/g, '/') + pad;
    var bin = atob(b64);
    var bytes = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) {
      bytes[i] = bin.charCodeAt(i);
    }
    return bytes.buffer;
  }

  function bufToB64url(buf) {
    var bytes = new Uint8Array(buf);
    var bin = '';
    for (var i = 0; i < bytes.byteLength; i++) {
      bin += String.fromCharCode(bytes[i]);
    }
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
  }

  function setStatus(el, msg, isError) {
    if (!el) return;
    el.hidden = !msg;
    el.textContent = msg || '';
    el.className = isError ? 'alert alert-error' : 'alert alert-success';
    el.style.marginTop = '12px';
  }

  window.stockslipPasskeyLogin = async function (nextUrl, statusElId) {
    var statusEl = document.getElementById(statusElId);
    if (!window.PublicKeyCredential || !navigator.credentials) {
      setStatus(statusEl, 'Passkeys are not supported by this browser.', true);
      return;
    }
    try {
      setStatus(statusEl, '', false);
      var beginURL = '/auth/passkey/login/begin';
      if (nextUrl) {
        beginURL += '?next=' + encodeURIComponent(nextUrl);
      }
      var res = await fetch(beginURL, { method: 'POST', credentials: 'same-origin' });
      var data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || 'Could not start passkey sign-in');
      }

      var pubKey = data.options.publicKey;
      pubKey.challenge = b64urlToBuf(pubKey.challenge);
      if (Array.isArray(pubKey.allowCredentials)) {
        pubKey.allowCredentials = pubKey.allowCredentials.map(function (c) {
          c.id = b64urlToBuf(c.id);
          return c;
        });
      }

      var assertion = await navigator.credentials.get({ publicKey: pubKey });
      if (!assertion) {
        throw new Error('Passkey prompt cancelled.');
      }

      var body = {
        id: assertion.id,
        rawId: bufToB64url(assertion.rawId),
        type: assertion.type,
        response: {
          authenticatorData: bufToB64url(assertion.response.authenticatorData),
          clientDataJSON: bufToB64url(assertion.response.clientDataJSON),
          signature: bufToB64url(assertion.response.signature),
          userHandle: assertion.response.userHandle ? bufToB64url(assertion.response.userHandle) : null
        }
      };

      var finRes = await fetch('/auth/passkey/login/finish?challenge_id=' + encodeURIComponent(data.challenge_id), {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      });
      var finData = await finRes.json();
      if (!finRes.ok) {
        throw new Error(finData.error || 'Passkey sign-in failed');
      }
      window.location.href = finData.redirect || '/accounts';
    } catch (err) {
      if (err && err.name === 'NotAllowedError') {
        setStatus(statusEl, 'Passkey sign-in was cancelled or timed out.', true);
      } else {
        setStatus(statusEl, (err && err.message) ? err.message : 'Passkey sign-in failed.', true);
      }
    }
  };

  window.stockslipPasskeyRegister = async function (nameInputId, statusElId, nextUrl) {
    var statusEl = document.getElementById(statusElId);
    var nameInput = document.getElementById(nameInputId);
    var label = nameInput && nameInput.value ? nameInput.value.trim() : 'Passkey';
    if (!window.PublicKeyCredential || !navigator.credentials) {
      setStatus(statusEl, 'Passkeys are not supported by this browser.', true);
      return;
    }
    try {
      setStatus(statusEl, '', false);
      var res = await fetch('/account/security/passkeys/register/begin', { method: 'POST', credentials: 'same-origin' });
      var data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || 'Could not start passkey registration');
      }

      var pubKey = data.options.publicKey;
      pubKey.challenge = b64urlToBuf(pubKey.challenge);
      pubKey.user.id = b64urlToBuf(pubKey.user.id);
      if (Array.isArray(pubKey.excludeCredentials)) {
        pubKey.excludeCredentials = pubKey.excludeCredentials.map(function (c) {
          c.id = b64urlToBuf(c.id);
          return c;
        });
      }

      var cred = await navigator.credentials.create({ publicKey: pubKey });
      if (!cred) {
        throw new Error('Passkey registration cancelled.');
      }

      var transports = [];
      if (cred.response && typeof cred.response.getTransports === 'function') {
        transports = cred.response.getTransports();
      }
      var body = {
        id: cred.id,
        rawId: bufToB64url(cred.rawId),
        type: cred.type,
        response: {
          attestationObject: bufToB64url(cred.response.attestationObject),
          clientDataJSON: bufToB64url(cred.response.clientDataJSON),
          transports: transports
        }
      };

      var finURL = '/account/security/passkeys/register/finish?challenge_id=' +
        encodeURIComponent(data.challenge_id) + '&name=' + encodeURIComponent(label);
      var finRes = await fetch(finURL, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      });
      var finData = await finRes.json();
      if (!finRes.ok) {
        throw new Error(finData.error || 'Passkey verification failed');
      }
      if (nextUrl) {
        window.location.href = nextUrl;
      } else {
        window.location.href = '/account/security?flash=' + encodeURIComponent('Passkey "' + label + '" registered.');
      }
    } catch (err) {
      if (err && err.name === 'NotAllowedError') {
        setStatus(statusEl, 'Passkey registration was cancelled or timed out.', true);
      } else {
        setStatus(statusEl, (err && err.message) ? err.message : 'Passkey registration failed.', true);
      }
    }
  };
})();
