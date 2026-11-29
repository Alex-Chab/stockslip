// StockSlip PWA Barcode & Product ID Scanner Controller
(() => {
  let stream = null;
  let rafId = null;
  let html5Qr = null;
  let audioCtx = null;
  let lastCode = '';
  let lastScanAt = 0;
  let deferredInstallPrompt = null;
  let videoDevices = [];
  let currentDeviceIdx = -1;
  let cameraStarting = false;

  // Mobile UX state:
  // - autoPauseAfterScan = true ("Single" mode): pauses & collapses viewfinder after each scan
  //   so scanned item details are immediately visible without stray background scans.
  // - cameraInView: pauses decoding automatically if the user scrolls away from the viewfinder.
  let autoPauseAfterScan = true;
  let scanPaused = false;
  let cameraInView = true;
  let visibilityObserver = null;

  // Register Service Worker for PWA installability
  if ('serviceWorker' in navigator) {
    window.addEventListener('load', () => {
      navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch(() => {});
    });
  }

  // Handle "Install App" prompt
  window.addEventListener('beforeinstallprompt', (e) => {
    e.preventDefault();
    deferredInstallPrompt = e;
    const btn = document.getElementById('pwa-install-btn');
    if (btn) btn.style.display = 'inline-flex';
  });

  window.installPWA = async () => {
    if (!deferredInstallPrompt) return;
    deferredInstallPrompt.prompt();
    await deferredInstallPrompt.userChoice;
    deferredInstallPrompt = null;
    const btn = document.getElementById('pwa-install-btn');
    if (btn) btn.style.display = 'none';
  };

  window.isCameraOpen = () => {
    const box = document.getElementById('camera-box');
    return !!(box && !box.hidden);
  };

  function unlockAudio() {
    try {
      const AudioContextCtor = window.AudioContext || window.webkitAudioContext;
      if (!AudioContextCtor) return;
      if (!audioCtx) audioCtx = new AudioContextCtor();
      if (audioCtx.state === 'suspended') audioCtx.resume().catch(() => {});
    } catch (_) {}
  }

  function beep() {
    try {
      const AudioContextCtor = window.AudioContext || window.webkitAudioContext;
      if (!AudioContextCtor) return;
      if (!audioCtx) audioCtx = new AudioContextCtor();
      if (audioCtx.state === 'suspended') audioCtx.resume().catch(() => {});
      const osc = audioCtx.createOscillator();
      const gain = audioCtx.createGain();
      osc.type = 'sine';
      osc.frequency.value = 1046;
      gain.gain.value = 0.08;
      osc.connect(gain);
      gain.connect(audioCtx.destination);
      osc.start();
      setTimeout(() => { try { osc.stop(); } catch (_) {} }, 90);
    } catch (_) {}
    if (navigator.vibrate) navigator.vibrate(45);
  }

  function setStatus(msg, isSuccess) {
    const status = document.getElementById('camera-status');
    if (!status) return;
    status.textContent = msg;
    status.style.color = isSuccess ? '#4ade80' : '#94a3b8';
  }

  function updateModeButton() {
    const btn = document.getElementById('camera-mode-btn');
    if (!btn) return;
    btn.textContent = autoPauseAfterScan ? 'Single' : 'Auto';
    btn.classList.toggle('active', !autoPauseAfterScan);
  }

  window.toggleScanMode = () => {
    autoPauseAfterScan = !autoPauseAfterScan;
    updateModeButton();
    setStatus(
      autoPauseAfterScan
        ? 'Single mode: pauses after each scan'
        : 'Auto mode: continuous scanning',
      false
    );
  };

  function pauseCameraAfterScan(code) {
    scanPaused = true;
    const viewport = document.getElementById('camera-viewport');
    const pausedBar = document.getElementById('camera-paused-bar');
    const pausedCode = document.getElementById('camera-paused-code');
    const video = document.getElementById('scanner-video');

    if (video && stream) {
      try { video.pause(); } catch (_) {}
    }
    if (html5Qr) {
      try { html5Qr.pause(true); } catch (_) {}
    }
    if (viewport) viewport.hidden = true;
    if (pausedCode) pausedCode.textContent = code;
    if (pausedBar) pausedBar.hidden = false;
  }

  window.resumeCameraScan = async () => {
    unlockAudio();
    scanPaused = false;
    lastCode = '';
    lastScanAt = 0;

    const viewport = document.getElementById('camera-viewport');
    const pausedBar = document.getElementById('camera-paused-bar');
    const video = document.getElementById('scanner-video');

    if (pausedBar) pausedBar.hidden = true;
    if (viewport) viewport.hidden = false;

    if (video && stream) {
      try { await video.play(); } catch (_) {}
    }
    if (html5Qr) {
      try { html5Qr.resume(); } catch (_) {}
    }
    setStatus('Align barcode in frame...', false);
  };

  function setupVisibilityObserver() {
    const box = document.getElementById('camera-box');
    if (!box || !('IntersectionObserver' in window)) return;
    if (visibilityObserver) visibilityObserver.disconnect();
    visibilityObserver = new IntersectionObserver(
      (entries) => {
        cameraInView = entries[0] ? entries[0].isIntersecting : true;
      },
      { threshold: 0.25 }
    );
    visibilityObserver.observe(box);
  }

  // Route scanned code into whichever active tab's input is currently visible
  window.submitScannedCode = (code, fromCamera) => {
    const clean = (code || '').trim();
    if (!clean) return;
    const now = Date.now();
    if (clean === lastCode && now - lastScanAt < 1400) return;
    lastCode = clean;
    lastScanAt = now;
    beep();

    if (fromCamera && window.isCameraOpen()) {
      if (autoPauseAfterScan) {
        pauseCameraAfterScan(clean);
      } else {
        setStatus('Scanned: ' + clean, true);
        setTimeout(() => {
          if (window.isCameraOpen() && !scanPaused) {
            setStatus('Align barcode in frame...', false);
          }
        }, 1400);
      }
    }

    const activePane = document.querySelector('.pwa-pane:not([hidden])');
    if (!activePane) return;
    const input = activePane.querySelector('input[data-scan-input="true"]');
    const form = input ? input.closest('form') : null;
    if (input && form) {
      input.value = clean;
      if (!navigator.onLine) {
        form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
      } else if (window.htmx) {
        window.htmx.trigger(form, 'submit');
      } else {
        form.requestSubmit();
      }
      setTimeout(() => {
        input.value = '';
        // Avoid popping up the mobile on-screen keyboard while camera is open
        if (!window.isCameraOpen()) input.focus();
      }, 120);
    }
  };

  window.switchPWATab = (tabName, url) => {
    document.querySelectorAll('.pwa-tab').forEach((b) => {
      b.classList.toggle('active', b.dataset.tab === tabName);
    });
    document.querySelectorAll('.pwa-pane').forEach((p) => {
      p.hidden = p.id !== 'pane-' + tabName;
    });
    const target = document.getElementById('pane-' + tabName);
    if (url && target && window.htmx) {
      window.htmx.ajax('GET', url, { target: '#' + target.id, swap: 'innerHTML' });
    }
    setTimeout(() => {
      if (window.isCameraOpen()) return;
      const inp = target && target.querySelector('input[data-scan-input="true"]');
      if (inp) inp.focus();
    }, 150);
  };

  async function refreshCameraList(activeDeviceId) {
    try {
      const devices = await navigator.mediaDevices.enumerateDevices();
      videoDevices = devices.filter((d) => d.kind === 'videoinput');
      const switchBtn = document.getElementById('camera-switch-btn');
      if (switchBtn) {
        switchBtn.style.display = videoDevices.length > 1 ? 'inline-flex' : 'none';
      }
      if (activeDeviceId) {
        const idx = videoDevices.findIndex((d) => d.deviceId === activeDeviceId);
        if (idx >= 0) currentDeviceIdx = idx;
      }
    } catch (_) {}
  }

  async function startBarcodeDetectorCamera(deviceId) {
    if (!('BarcodeDetector' in window)) return false;

    const desiredFormats = ['ean_13', 'ean_8', 'upc_a', 'upc_e', 'code_128', 'code_39', 'qr_code'];
    let formats = desiredFormats;
    try {
      if (typeof window.BarcodeDetector.getSupportedFormats === 'function') {
        const supported = await window.BarcodeDetector.getSupportedFormats();
        const filtered = desiredFormats.filter((f) => supported.includes(f));
        if (filtered.length > 0) formats = filtered;
      }
    } catch (_) {}

    const videoConstraints = deviceId
      ? { deviceId: { exact: deviceId }, width: { ideal: 1280 }, height: { ideal: 720 } }
      : { facingMode: { ideal: 'environment' }, width: { ideal: 1280 }, height: { ideal: 720 } };

    stream = await navigator.mediaDevices.getUserMedia({
      video: videoConstraints,
      audio: false
    });

    const track = stream.getVideoTracks()[0];
    if (track) {
      const settings = track.getSettings ? track.getSettings() : {};
      await refreshCameraList(settings.deviceId);
      if (track.applyConstraints) {
        track.applyConstraints({ advanced: [{ focusMode: 'continuous' }] }).catch(() => {});
      }
    }

    const video = document.getElementById('scanner-video');
    const videoWrap = video ? video.closest('.scanner-video-wrap') : null;
    const guide = document.getElementById('scanner-guide');
    const reader = document.getElementById('html5qr-reader');
    if (reader) {
      reader.innerHTML = '';
      reader.hidden = true;
    }
    if (videoWrap) videoWrap.hidden = false;
    video.hidden = false;
    video.setAttribute('playsinline', 'true');
    video.muted = true;
    video.srcObject = stream;
    await video.play();
    if (guide) guide.style.display = 'flex';

    const detector = new window.BarcodeDetector({ formats });
    setStatus('Align barcode in frame...', false);

    let lastDetectAt = 0;
    let busy = false;
    const loop = (ts) => {
      if (!stream) return;
      rafId = requestAnimationFrame(loop);
      if (scanPaused || !cameraInView || document.hidden) return;
      if (busy || ts - lastDetectAt < 100) return;
      if (video.readyState < 2 || !video.videoWidth || !video.videoHeight) return;
      busy = true;
      lastDetectAt = ts;
      detector.detect(video)
        .then((codes) => {
          if (scanPaused || !cameraInView) return;
          if (codes && codes.length > 0 && codes[0].rawValue) {
            window.submitScannedCode(codes[0].rawValue, true);
          }
        })
        .catch(() => {})
        .finally(() => { busy = false; });
    };
    rafId = requestAnimationFrame(loop);
    return true;
  }

  async function startHtml5QrCamera(deviceId) {
    if (!window.Html5Qrcode) return false;
    const video = document.getElementById('scanner-video');
    const videoWrap = video ? video.closest('.scanner-video-wrap') : null;
    const guide = document.getElementById('scanner-guide');
    const reader = document.getElementById('html5qr-reader');
    if (videoWrap) videoWrap.hidden = true;
    if (video) video.hidden = true;
    if (guide) guide.style.display = 'none';
    if (reader) reader.hidden = false;

    const formats = window.Html5QrcodeSupportedFormats ? [
      window.Html5QrcodeSupportedFormats.EAN_13,
      window.Html5QrcodeSupportedFormats.EAN_8,
      window.Html5QrcodeSupportedFormats.UPC_A,
      window.Html5QrcodeSupportedFormats.UPC_E,
      window.Html5QrcodeSupportedFormats.CODE_128,
      window.Html5QrcodeSupportedFormats.CODE_39,
      window.Html5QrcodeSupportedFormats.QR_CODE
    ] : undefined;

    html5Qr = new window.Html5Qrcode('html5qr-reader', formats ? { formatsToSupport: formats, verbose: false } : false);
    const cameraConfig = deviceId || { facingMode: 'environment' };
    const scanConfig = {
      fps: 12,
      qrbox: (vw, vh) => ({
        width: Math.max(180, Math.floor(vw * 0.85)),
        height: Math.max(88, Math.floor(Math.min(vh * 0.56, 140)))
      }),
      videoConstraints: deviceId
        ? { deviceId: { exact: deviceId }, width: { ideal: 1280 }, height: { ideal: 720 } }
        : { facingMode: { ideal: 'environment' }, width: { ideal: 1280 }, height: { ideal: 720 } }
    };

    await html5Qr.start(
      cameraConfig,
      scanConfig,
      (decodedText) => {
        if (scanPaused || !cameraInView || document.hidden) return;
        window.submitScannedCode(decodedText, true);
      },
      () => {}
    );
    await refreshCameraList(deviceId);
    setStatus('Align barcode in frame...', false);
    return true;
  }

  async function startCamera(deviceId) {
    if (cameraStarting) return;
    cameraStarting = true;
    scanPaused = false;
    const viewport = document.getElementById('camera-viewport');
    const pausedBar = document.getElementById('camera-paused-bar');
    if (viewport) viewport.hidden = false;
    if (pausedBar) pausedBar.hidden = true;
    updateModeButton();
    setupVisibilityObserver();

    try {
      if (!window.isSecureContext || !navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
        setStatus('Camera requires HTTPS on mobile. Open this app via an https:// URL.', false);
        return;
      }

      setStatus('Starting camera...', false);

      // 1. Prefer BarcodeDetector (native on Android Chrome, ZXing-C++ WASM polyfill on iOS Safari)
      try {
        const started = await startBarcodeDetectorCamera(deviceId);
        if (started) return;
      } catch (err) {
        await stopCamera();
        if (err && (err.name === 'NotAllowedError' || err.name === 'PermissionDeniedError')) {
          setStatus('Camera permission denied. Allow camera access in browser settings.', false);
          return;
        }
      }

      // 2. Fallback to html5-qrcode
      try {
        const started = await startHtml5QrCamera(deviceId);
        if (started) return;
      } catch (err) {
        await stopCamera();
        setStatus('Camera error: ' + (err && err.message ? err.message : err), false);
        return;
      }

      setStatus('Camera barcode decoding is not supported in this browser; use a USB/Bluetooth scanner or type the Product ID/barcode below.', false);
    } finally {
      cameraStarting = false;
    }
  }

  window.toggleCameraScanner = async () => {
    const box = document.getElementById('camera-box');
    const btn = document.getElementById('camera-toggle-btn');
    const label = document.getElementById('camera-toggle-label');
    if (!box) return;

    unlockAudio();

    if (!box.hidden) {
      await stopCamera();
      box.hidden = true;
      if (label) label.textContent = 'Camera';
      else if (btn) btn.textContent = 'Camera';
      if (btn) {
        btn.classList.remove('is-active');
        btn.setAttribute('aria-pressed', 'false');
      }
      return;
    }

    box.hidden = false;
    if (label) label.textContent = 'Close';
    else if (btn) btn.textContent = 'Close';
    if (btn) {
      btn.classList.add('is-active');
      btn.setAttribute('aria-pressed', 'true');
    }
    await startCamera();
  };

  window.switchCameraDevice = async () => {
    if (videoDevices.length < 2 || cameraStarting) return;
    currentDeviceIdx = (currentDeviceIdx + 1) % videoDevices.length;
    const nextDevice = videoDevices[currentDeviceIdx];
    await stopCamera();
    await startCamera(nextDevice.deviceId);
  };

  async function stopCamera() {
    scanPaused = false;
    if (visibilityObserver) {
      visibilityObserver.disconnect();
      visibilityObserver = null;
    }
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = null;
    }
    const video = document.getElementById('scanner-video');
    const videoWrap = video ? video.closest('.scanner-video-wrap') : null;
    const guide = document.getElementById('scanner-guide');
    const reader = document.getElementById('html5qr-reader');
    const viewport = document.getElementById('camera-viewport');
    const pausedBar = document.getElementById('camera-paused-bar');
    if (guide) guide.style.display = 'none';
    if (viewport) viewport.hidden = false;
    if (pausedBar) pausedBar.hidden = true;
    if (videoWrap) videoWrap.hidden = true;
    if (video) {
      video.pause();
      video.srcObject = null;
      video.hidden = true;
    }
    if (reader) reader.hidden = true;
    if (stream) {
      stream.getTracks().forEach((t) => t.stop());
      stream = null;
    }
    if (html5Qr) {
      try { await html5Qr.stop(); } catch (_) {}
      try { html5Qr.clear(); } catch (_) {}
      html5Qr = null;
    }
  }
})();
