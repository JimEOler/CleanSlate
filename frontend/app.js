import {
  STEP_NAMES,
  buildConfirmationSummary,
  buildResultFacts,
  canStartWipe,
  createInitialProgress,
  defaultMethodForDrive,
  deriveMethodCards,
  displaySerial,
  escapeHtml,
  formatBinaryBytes,
  formatBusMediaShort,
  formatBytes,
  formatDuration,
  formatHostBadge,
  formatNumber,
  formatThroughput,
  formatVolumeDisplayName,
  getRemovableFlashNotice,
  getVolumeLockGuidance,
  invalidatePreFlight,
  reconcileScanSelection,
  sameStableIdentity,
  sanitizeMethodLabel,
} from './state.js';

const SVG_CHECK_GREEN = `
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="#559B3B" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path d="M20 6 9 17l-5-5"></path>
  </svg>
`;

const SVG_CHECK_WHITE = `
  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="3.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path d="M20 6 9 17l-5-5"></path>
  </svg>
`;

const SVG_FAIL_ORANGE = `
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="#E35205" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <circle cx="12" cy="12" r="9"></circle>
    <path d="m15 9-6 6M9 9l6 6"></path>
  </svg>
`;

const SVG_X_WHITE = `
  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path d="m16 8-8 8M8 8l8 8"></path>
  </svg>
`;

const state = {
  screen: 'boot', // 'boot' | 'gate' | 'target' | 'method' | 'confirm' | 'wipe' | 'result' | 'report'
  startup: null,
  gateError: '',
  relaunching: false,

  scanResult: {
    drives: [],
    globalBlockReason: '',
    mappedVolumeCount: 0,
    scannedAt: '',
  },
  scanning: false,
  scanError: '',

  selectedDiskNumber: null,
  activeDrive: null,
  selectedMethod: '',

  preFlight: null,
  preFlightLoading: false,
  preFlightError: '',
  confirmed: false,
  wipeStarting: false,
  startError: '',

  progress: null,
  wipeCancelPrompt: false,
  wipeCancelling: false,
  wipeCancelError: '',
  closeBlockedNotice: '',

  lastPayload: null,
  reportNotice: '',
  reportNoticeKind: '', // '' | 'success' | 'error'
  copiedRecently: false,
  savingReport: false,
};

let copyTimerId = null;
let preFlightReqId = 0;

function clearCopyTimer() {
  if (copyTimerId) {
    clearTimeout(copyTimerId);
    copyTimerId = null;
  }
  state.copiedRecently = false;
}

function appApi() {
  return window.go?.gui?.App || null;
}

function runtimeApi() {
  return window.runtime || null;
}

function errorMessage(err) {
  if (!err) {
    return 'Unknown error';
  }
  if (typeof err === 'string') {
    return err;
  }
  return err.message || String(err);
}

function isRailLocked() {
  return state.screen === 'confirm' || state.screen === 'wipe' || state.preFlightLoading || state.wipeStarting;
}

function selectedDrive() {
  if ((state.screen === 'confirm' || state.screen === 'wipe') && state.activeDrive) {
    return state.activeDrive;
  }
  const drives = state.scanResult?.drives || [];
  if (state.screen === 'confirm' && state.preFlight?.drive && state.preFlight.drive.DiskNumber === state.selectedDiskNumber) {
    return state.preFlight.drive;
  }
  return drives.find((d) => d.DiskNumber === state.selectedDiskNumber) || null;
}

function activeBreadcrumbIndex() {
  switch (state.screen) {
    case 'target':
      return 0;
    case 'method':
      return 1;
    case 'confirm':
      return 2;
    case 'wipe':
      return 3;
    case 'result':
    case 'report':
      return 4;
    default:
      return 0;
  }
}

function formatMediaDetail(drive) {
  const media = drive?.Identity?.Media || 'Unknown';
  const bus = drive?.Identity?.Bus || 'Unknown';
  if (media === 'HDD') {
    return drive?.SpindleRPM > 0 ? `HDD, ${formatNumber(drive.SpindleRPM)} rpm` : 'HDD';
  }
  if (media === 'NVMe' || (media === 'SSD' && bus === 'NVMe')) {
    return 'SSD (NVMe)';
  }
  if (media === 'SSD') {
    return 'SSD';
  }
  return media;
}

function formatBusDetail(drive) {
  const bus = drive?.Identity?.Bus || 'Unknown';
  if (drive?.IsUSB || bus === 'USB') {
    const bridge = (drive?.USBBridge || '').trim();
    return bridge ? `USB · bridge ${bridge}` : 'USB · External';
  }
  return `${bus} · Internal`;
}

function formatVolumeInfo(vol) {
  const parts = [];
  if (vol?.FileSystem) {
    parts.push(vol.FileSystem);
  }
  if (vol?.SizeBytes > 0) {
    parts.push(formatBinaryBytes(vol.SizeBytes));
  }
  if (vol?.Role) {
    parts.push(vol.Role);
  }
  if (vol?.IsForeignOS) {
    parts.push('inactive OS');
  }
  return parts.join(' · ') || 'Partition';
}

function renderBreadcrumbs() {
  const activeIdx = activeBreadcrumbIndex();
  const parts = [];
  STEP_NAMES.forEach((label, index) => {
    const cls = index === activeIdx ? 'crumb is-active' : 'crumb';
    parts.push(`<span class="${cls}">${escapeHtml(label)}</span>`);
    if (index < STEP_NAMES.length - 1) {
      parts.push(`<span class="crumb-sep">/</span>`);
    }
  });
  return `<nav class="breadcrumbs" aria-label="Wipe steps">${parts.join('')}</nav>`;
}

function renderTargetBanner(drive) {
  if (!drive) {
    return '';
  }
  const model = escapeHtml(drive.Identity?.Model || 'Unknown Drive');
  const cap = escapeHtml(formatBytes(drive.Identity?.CapacityBytes || 0));
  const serial = escapeHtml(displaySerial(drive) || 'Not reported');
  const devPath = escapeHtml(drive.DevicePath || `\\\\.\\PHYSICALDRIVE${drive.DiskNumber}`);
  const busMedia = escapeHtml(`${drive.Identity?.Bus || 'Unknown'} ${drive.Identity?.Media || 'Unknown'}`);
  return `
    <div class="target-banner">
      <div>
        <div class="target-banner-eyebrow">Target</div>
        <div class="target-banner-title">${model} · ${cap}</div>
      </div>
      <div class="target-banner-meta">
        <div>Serial ${serial}</div>
        <div>${devPath} · ${busMedia}</div>
      </div>
    </div>
  `;
}

function renderFlashNotice(drive) {
  const flashNotice = getRemovableFlashNotice(drive);
  if (!flashNotice) {
    return '';
  }
  return `
    <div class="notice notice--warning">
      <div class="notice-title">${escapeHtml(flashNotice.title)}</div>
      <div>${escapeHtml(flashNotice.body)}</div>
    </div>
  `;
}

function renderHostAndGlobalBanners() {
  const banners = [];
  const warning = (state.startup?.host?.Warning || '').trim();
  if (warning) {
    banners.push(`
      <div class="notice notice--warning" role="status">
        <div class="notice-title">Non-AMD hardware notice</div>
        <div>${escapeHtml(warning)}</div>
      </div>
    `);
  }
  const globalBlock = (state.scanResult?.globalBlockReason || '').trim();
  if (globalBlock) {
    banners.push(`
      <div class="notice notice--danger" role="alert">
        <div class="notice-title">Host topology safety block — wiping is disabled</div>
        <div>${escapeHtml(globalBlock)}</div>
      </div>
    `);
  }
  if (state.scanError) {
    banners.push(`
      <div class="notice notice--danger" role="alert">
        <div class="notice-title">Drive scan failed</div>
        <div>${escapeHtml(state.scanError)}</div>
      </div>
    `);
  }
  if (banners.length === 0) {
    return '';
  }
  return `<div class="pane-banners">${banners.join('')}</div>`;
}

function renderRail() {
  const locked = isRailLocked();
  const drives = state.scanResult?.drives || [];

  const cardsHtml = drives.length === 0
    ? `<div class="rail-empty">${state.scanning ? 'Scanning physical drives…' : 'No physical drives found.'}</div>`
    : drives.map((drive) => {
        const isSelected = drive.DiskNumber === state.selectedDiskNumber;
        const elig = drive.Eligibility || 'blocked';
        let dotClass = 'status-dot--blocked';
        if (elig === 'eligible_overwrite' || elig === 'eligible_native_sanitize') {
          dotClass = 'status-dot--eligible';
        } else if (elig === 'protected') {
          dotClass = 'status-dot--protected';
        }
        const classes = ['drive-card'];
        if (isSelected) classes.push('is-selected');
        if (locked) classes.push('is-locked');

        const capShort = formatBytes(drive.Identity?.CapacityBytes || 0);
        const meta = `Disk ${drive.DiskNumber} · ${capShort} · ${formatBusMediaShort(drive)}`;
        return `
          <button
            type="button"
            class="${classes.join(' ')}"
            data-action="select-drive"
            data-disk="${drive.DiskNumber}"
            ${locked ? 'disabled' : ''}
          >
            <span class="drive-card-model">${escapeHtml(drive.Identity?.Model || 'Unknown Drive')}</span>
            <span class="drive-card-meta">${escapeHtml(meta)}</span>
            <span class="drive-card-status">
              <span class="status-dot ${dotClass}"></span>
              <span>${escapeHtml(drive.StatusLabel || elig)}</span>
            </span>
          </button>
        `;
      }).join('');

  let footerText = '';
  if (state.screen === 'wipe') {
    footerText = 'Drive selection is locked while a wipe is running.';
  } else if (locked) {
    footerText = 'Drive selection is locked while safety checks hold volume locks.';
  } else if (state.scanning) {
    footerText = 'Scanning physical drives…';
  } else if (state.scanResult?.scannedAt) {
    footerText = `${drives.length} ${drives.length === 1 ? 'drive' : 'drives'} found · scanned ${state.scanResult.scannedAt}`;
  } else {
    footerText = 'Waiting for drive scan';
  }

  return `
    <aside class="rail" aria-label="Physical drives">
      <div class="rail-header">
        <span class="rail-title">Physical drives</span>
        ${locked ? '' : `<button type="button" class="rail-rescan" data-action="rescan" ${state.scanning ? 'disabled' : ''}>${state.scanning ? 'Scanning…' : 'Rescan'}</button>`}
      </div>
      <div class="rail-list">${cardsHtml}</div>
      <div class="rail-footer">${escapeHtml(footerText)}</div>
    </aside>
  `;
}

function renderGateScreen() {
  const host = state.startup?.host;
  const unsupported = host && host.SupportedOS === false;
  const hostBadge = formatHostBadge(host);
  const warning = (host?.Warning || '').trim();

  if (unsupported) {
    return `
      <div class="gate-screen">
        <div class="accent-bar"></div>
        <div class="gate-title">Unsupported Windows environment</div>
        <div class="gate-body">${escapeHtml(host.BlockReason || 'Clean Slate requires Windows 11 x64 (build 22000 or later).')}</div>
        <div class="gate-actions">
          <button type="button" class="btn btn-lg" data-action="quit">Close</button>
        </div>
        <div class="gate-host">${escapeHtml(hostBadge)}</div>
      </div>
    `;
  }

  return `
    <div class="gate-screen">
      <div class="accent-bar"></div>
      <div class="gate-title">Administrator access required</div>
      <div class="gate-body">Clean Slate needs administrator rights to list physical drives and to erase them. No drives have been read yet.</div>
      ${warning ? `<div class="notice notice--warning gate-alert"><div class="notice-title">Non-AMD hardware notice</div><div>${escapeHtml(warning)}</div></div>` : ''}
      ${state.gateError ? `<div class="notice notice--danger gate-alert">${escapeHtml(state.gateError)}</div>` : ''}
      <div class="gate-actions">
        <button type="button" class="btn btn-lg" data-action="quit">Close</button>
        <button type="button" class="btn btn--primary btn-lg" data-action="relaunch-elevated" ${state.relaunching ? 'disabled' : ''}>
          ${state.relaunching ? 'Requesting Elevation…' : 'Restart as Administrator'}
        </button>
      </div>
      <div class="gate-host">${escapeHtml(hostBadge)}</div>
    </div>
  `;
}

function renderTargetScreen(drive) {
  if (!drive) {
    return {
      body: `
        <h1 class="screen-heading">Select a drive</h1>
        <div class="notice notice--warning">
          ${state.scanning ? 'Enumerating physical drives…' : 'No physical drives are available to inspect. Connect a drive and press Rescan.'}
        </div>
      `,
      footer: `
        <div class="footer-note"></div>
        <button type="button" class="btn btn--primary" disabled>Choose Method</button>
      `,
    };
  }

  const cap = drive.Identity?.CapacityBytes || 0;
  const serial = displaySerial(drive) || 'Not reported';
  const sectorText = drive.LogicalSectorBytes
    ? `${drive.LogicalSectorBytes} logical / ${drive.PhysicalSectorBytes || drive.LogicalSectorBytes} physical`
    : 'Unavailable';

  const volumes = Array.isArray(drive.Volumes) ? drive.Volumes : [];
  const volumesHtml = volumes.length === 0
    ? `<div class="volume-row"><span class="volume-info">No mounted volumes or partitions reported (raw / unpartitioned disk).</span></div>`
    : volumes.map((vol) => `
        <div class="volume-row">
          <span class="volume-name">${escapeHtml(formatVolumeDisplayName(vol))}</span>
          <span class="volume-info">${escapeHtml(formatVolumeInfo(vol))}</span>
        </div>
      `).join('');

  const elig = drive.Eligibility || 'blocked';
  const blockReasons = Array.isArray(drive.BlockReasons) ? drive.BlockReasons : [];
  const foreignParts = Array.isArray(drive.ForeignOSPartitions) ? drive.ForeignOSPartitions : [];
  const globalBlocked = Boolean((state.scanResult?.globalBlockReason || '').trim());

  let statusNoticeHtml = '';
  if (elig === 'eligible_overwrite') {
    statusNoticeHtml = `
      <div class="notice notice--success">
        <div class="notice-title">Eligible for overwrite</div>
        <div>Media type and identity are confirmed. No protected volume maps to this drive.</div>
      </div>
    `;
  } else if (elig === 'eligible_native_sanitize') {
    statusNoticeHtml = `
      <div class="notice notice--success">
        <div class="notice-title">Eligible for device-native sanitize</div>
        <div>${escapeHtml(drive.NativeSanitizeNote || 'SSD/NVMe media and firmware sanitize support are confirmed. No protected volume maps to this drive.')}</div>
      </div>
    `;
  } else if (elig === 'protected') {
    statusNoticeHtml = `
      <div class="notice notice--danger">
        <div class="notice-title">This drive is protected and cannot be wiped</div>
        <div>It holds storage that Windows is using right now.</div>
        ${blockReasons.length ? `<ul class="notice-list">${blockReasons.map((r) => `<li>${escapeHtml(r)}</li>`).join('')}</ul>` : ''}
      </div>
    `;
  } else {
    const blockedBody = drive.IsUSB
      ? 'This drive cannot be wiped safely. USB bridges or missing hardware identity are blocked fail-closed.'
      : 'Fail-closed safety checks blocked this drive from wiping.';
    statusNoticeHtml = `
      <div class="notice notice--danger">
        <div class="notice-title">No wipe method is available for this drive</div>
        <div>${escapeHtml(blockedBody)}</div>
        ${blockReasons.length ? `<ul class="notice-list">${blockReasons.map((r) => `<li>${escapeHtml(r)}</li>`).join('')}</ul>` : ''}
      </div>
    `;
  }

  const flashNoticeHtml = elig === 'eligible_overwrite' ? renderFlashNotice(drive) : '';

  const foreignNoticeHtml = foreignParts.length > 0
    ? `
      <div class="notice notice--warning">
        <div class="notice-title">Inactive / foreign OS partitions detected</div>
        <div>${escapeHtml(foreignParts.join(', '))}</div>
      </div>
    `
    : '';

  const canProceed = !globalBlocked && (elig === 'eligible_overwrite' || elig === 'eligible_native_sanitize');

  return {
    body: `
      <h1 class="screen-heading">${escapeHtml(drive.Identity?.Model || 'Unknown Drive')}</h1>
      <div class="kv-grid">
        <div class="kv-key">Capacity</div><div class="kv-val">${escapeHtml(`${formatBytes(cap)} (${formatNumber(cap)} bytes)`)}</div>
        <div class="kv-key">Media type</div><div class="kv-val">${escapeHtml(formatMediaDetail(drive))}</div>
        <div class="kv-key">Serial</div><div class="kv-val mono">${escapeHtml(serial)}</div>
        <div class="kv-key">Bus</div><div class="kv-val">${escapeHtml(formatBusDetail(drive))}</div>
        <div class="kv-key">Device path</div><div class="kv-val mono">${escapeHtml(drive.DevicePath || `\\\\.\\PHYSICALDRIVE${drive.DiskNumber}`)}</div>
        <div class="kv-key">Sector size</div><div class="kv-val">${escapeHtml(sectorText)}</div>
      </div>
      <div>
        <div class="section-label">Volumes on this drive</div>
        ${volumesHtml}
      </div>
      ${statusNoticeHtml}
      ${flashNoticeHtml}
      ${foreignNoticeHtml}
    `,
    footer: `
      <div class="footer-note"></div>
      <button type="button" class="btn btn--primary" data-action="to-method" ${canProceed ? '' : 'disabled'}>Choose Method</button>
    `,
  };
}

function renderMethodScreen(drive) {
  const cards = deriveMethodCards(drive);
  const cardsHtml = cards.map((card) => {
    const selected = card.enabled && state.selectedMethod === card.id;
    const cls = ['method-card'];
    if (selected) cls.push('is-selected');
    if (!card.enabled) cls.push('is-disabled');

    return `
      <button
        type="button"
        class="${cls.join(' ')}"
        data-action="select-method"
        data-method="${escapeHtml(card.id)}"
        ${card.enabled ? '' : 'disabled'}
        aria-pressed="${selected ? 'true' : 'false'}"
      >
        <span class="radio-dot" aria-hidden="true"></span>
        <span class="method-main">
          <span class="method-title" style="display:block">${escapeHtml(card.title)}</span>
          <span class="method-desc" style="display:block">${escapeHtml(card.description)}</span>
          ${card.disabledReason ? `<span class="method-note" style="display:block">${escapeHtml(card.disabledReason)}</span>` : ''}
          ${card.note ? `<span class="method-note" style="display:block">${escapeHtml(card.note)}</span>` : ''}
        </span>
        <span class="method-eta">
          ${escapeHtml(card.passesText)}${card.etaText ? `<br>${escapeHtml(card.etaText)}` : ''}
        </span>
      </button>
    `;
  }).join('');

  const canRunChecks = Boolean(state.selectedMethod && cards.some((c) => c.enabled && c.id === state.selectedMethod));
  const flashNoticeHtml = renderFlashNotice(drive);

  return {
    body: `
      <h1 class="screen-heading">Choose a wipe method</h1>
      <div class="method-list">${cardsHtml}</div>
      ${flashNoticeHtml}
    `,
    footer: `
      <div class="footer-note">Methods are never substituted. If the selected method fails, the wipe stops.</div>
      <button type="button" class="btn" data-action="back-to-target">Back</button>
      <button type="button" class="btn btn--primary" data-action="run-checks" ${canRunChecks && !state.preFlightLoading ? '' : 'disabled'}>
        ${state.preFlightLoading ? 'Running Safety Checks…' : 'Run Safety Checks'}
      </button>
    `,
  };
}

function renderConfirmScreen(drive) {
  if (state.preFlightLoading) {
    return {
      body: `
        <h1 class="screen-heading">Running safety checks…</h1>
        <div class="notice">Re-enumerating drives, verifying hardware identity, evaluating topology, and locking target volumes.</div>
      `,
      footer: `
        <div class="footer-note">Checks run again when you press Wipe Drive.</div>
        <button type="button" class="btn" data-action="cancel-preflight">Back</button>
        <button type="button" class="btn btn--danger" disabled>Wipe Drive</button>
      `,
    };
  }

  const pf = state.preFlight;
  const checks = Array.isArray(pf?.checks) ? pf.checks : [];
  const passed = Boolean(pf?.passed);

  const checksHtml = checks.length === 0
    ? ''
    : `
      <div class="checks-list">
        ${checks.map((c) => `
          <div class="check-row">
            <span class="check-icon">${c.Passed ? SVG_CHECK_GREEN : SVG_FAIL_ORANGE}</span>
            <span class="check-name">${escapeHtml(c.Name)}</span>
            <span class="check-detail ${c.Passed ? '' : 'check-detail--fail'}">
              ${escapeHtml(c.Passed ? (c.Detail || 'Passed') : (c.Error || c.Detail || 'Failed'))}
            </span>
          </div>
        `).join('')}
      </div>
    `;

  const confirmDrive = pf?.drive?.Identity?.Model ? pf.drive : drive;
  const summary = buildConfirmationSummary(confirmDrive, state.selectedMethod);
  const lockGuidance = getVolumeLockGuidance(pf, state.preFlightError, state.startError, confirmDrive);
  const lockGuidanceHtml = lockGuidance
    ? `
      <div class="notice" style="margin-top:8px">
        <div class="notice-title">${escapeHtml(lockGuidance.title)}</div>
        <div>${escapeHtml(lockGuidance.intro)}</div>
        <ul class="notice-reasons">
          ${lockGuidance.steps.map((s) => `<li>${escapeHtml(s)}</li>`).join('')}
        </ul>
      </div>
    `
    : '';

  let actionBoxHtml = '';
  if (state.startError) {
    actionBoxHtml = `
      <div class="notice notice--danger" role="alert">
        <div class="notice-title">Wipe refused</div>
        <div>${escapeHtml(state.startError)} Re-run safety checks before trying again.</div>
      </div>
      ${lockGuidanceHtml}
    `;
  } else if (state.preFlightError || !passed) {
    const errDetail = state.preFlightError || pf?.error || 'One or more safety checks failed. Volume locks were released.';
    actionBoxHtml = `
      <div class="notice notice--danger" role="alert">
        <div class="notice-title">Safety checks failed — wipe blocked</div>
        <div>${escapeHtml(errDetail)}</div>
      </div>
      ${lockGuidanceHtml}
    `;
  } else {
    actionBoxHtml = `
      <div class="confirm-box">
        <div><strong>This cannot be undone.</strong> ${escapeHtml(summary.warningText)}</div>
        ${summary.flashWarningText ? `<div class="confirm-foreign"><strong>Removable flash notice:</strong> ${escapeHtml(summary.flashWarningText)}</div>` : ''}
        ${summary.foreignWarningText ? `<div class="confirm-foreign"><strong>Foreign OS warning:</strong> ${escapeHtml(summary.foreignWarningText)}</div>` : ''}
        <label class="confirm-check-label">
          <input
            type="checkbox"
            id="confirm-wipe-checkbox"
            class="confirm-checkbox-native"
            ${state.confirmed ? 'checked' : ''}
          >
          <span class="confirm-checkbox-box" aria-hidden="true">${state.confirmed ? SVG_CHECK_WHITE : ''}</span>
          <span>I confirm that <strong>${escapeHtml(summary.model)}, ${escapeHtml(summary.capacityText)}, serial ${escapeHtml(summary.serialOrUniqueId || 'Unavailable')}</strong> is the drive I intend to erase.</span>
        </label>
      </div>
    `;
  }

  const startEnabled = canStartWipe(pf, state.confirmed) && !state.wipeStarting;
  const headingText = state.startError
    ? 'Wipe refused. Re-run safety checks.'
    : passed
      ? 'Safety checks passed. Confirm the wipe.'
      : 'Safety checks failed. Wipe cannot proceed.';

  return {
    body: `
      <h1 class="screen-heading">${headingText}</h1>
      ${checksHtml}
      ${actionBoxHtml}
    `,
    footer: `
      <div class="footer-note">Checks run again when you press Wipe Drive.</div>
      <button type="button" class="btn" data-action="cancel-preflight" ${state.wipeStarting ? 'disabled' : ''}>Back</button>
      ${(!passed || state.preFlightError || state.startError)
        ? `<button type="button" class="btn btn--primary" data-action="run-checks">Re-run Safety Checks</button>`
        : `<button type="button" id="wipe-drive-btn" class="btn btn--danger" data-action="start-wipe" ${startEnabled ? '' : 'disabled'}>${state.wipeStarting ? 'Starting Wipe…' : 'Wipe Drive'}</button>`
      }
    `,
  };
}

function renderPassNode(pass, index, total, method, progress) {
  const st = (pass.State || 'pending').toLowerCase();
  const isLast = index === total - 1;
  let nodeClass = 'timeline-node--pending';
  let nodeIcon = '';
  if (st === 'completed') {
    nodeClass = 'timeline-node--completed';
    nodeIcon = SVG_CHECK_WHITE;
  } else if (st === 'writing' || st === 'verifying' || st === 'running') {
    nodeClass = 'timeline-node--active';
  } else if (st === 'failed') {
    nodeClass = 'timeline-node--failed';
    nodeIcon = SVG_X_WHITE;
  } else if (st === 'inconclusive') {
    nodeClass = 'timeline-node--inconclusive';
  }

  const lineHtml = isLast
    ? ''
    : `<span class="timeline-line ${st === 'completed' ? 'timeline-line--completed' : ''}"></span>`;

  if (method === 'native_sanitize') {
    const isRunning = st === 'running';
    const statusLabel = st === 'completed'
      ? `Completed · ${formatDuration((pass.Duration || 0) / 1e9)}`
      : st === 'failed'
        ? 'Failed'
        : st === 'inconclusive'
          ? 'Interrupted'
          : 'Executing in drive firmware';
    return `
      <div class="timeline-item">
        <div class="timeline-rail">
          <span class="timeline-node ${nodeClass}">${nodeIcon}</span>
        </div>
        <div class="timeline-content">
          <div class="timeline-row">
            <span class="timeline-title">${escapeHtml(`${pass.Name} · ${pass.Pattern || 'Firmware sanitize'}`)}</span>
            <span>${escapeHtml(statusLabel)}</span>
          </div>
          <div class="timeline-track">
            <div class="timeline-fill ${isRunning ? 'timeline-fill--indeterminate' : 'timeline-fill--completed'}" style="${isRunning ? '' : 'width: 100%'}"></div>
          </div>
          <div class="timeline-sub">${escapeHtml(progress.StatusText || 'Firmware sanitize running…')}</div>
        </div>
      </div>
    `;
  }

  const patternLabel = pass.Pattern === 'crypto/rand' ? 'Random data' : (pass.Pattern || '');
  const passNum = pass.Index || index + 1;
  const activePass = progress.CurrentPass === passNum;
  const passPct = st === 'completed'
    ? 100
    : activePass
      ? Math.max(0, Math.min(100, Number(progress.PassPercent) || 0))
      : 0;

  const isFast = method === 'fast';
  let rightText = 'Waiting';
  if (st === 'completed') {
    rightText = isFast
      ? `Written and flushed · ${formatDuration((pass.Duration || 0) / 1e9)}`
      : `Written and verified · ${formatDuration((pass.Duration || 0) / 1e9)}`;
  } else if (st === 'writing' || st === 'verifying') {
    const phase = isFast ? 'writing (no read-back)' : (st === 'verifying' ? 'verifying' : 'writing and verifying');
    rightText = `${Math.floor(passPct)}% · ${phase}`;
  } else if (st === 'failed') {
    rightText = 'Failed';
  } else if (st === 'inconclusive') {
    rightText = 'Interrupted';
  }

  let fillHtml = '';
  if (st === 'completed') {
    fillHtml = `<div class="timeline-fill timeline-fill--completed"></div>`;
  } else if (st === 'writing' || st === 'verifying' || st === 'failed' || st === 'inconclusive') {
    fillHtml = `<div class="timeline-fill timeline-fill--active" style="width:${passPct.toFixed(1)}%"></div>`;
  }

  const showStats = st !== 'pending' || pass.BytesWritten > 0 || pass.BytesVerified > 0;
  const mismatchLabel = pass.Mismatches === 1 ? 'mismatch' : 'mismatches';
  const statsLine = showStats
    ? (isFast
      ? `<div class="timeline-sub">${escapeHtml(`${formatBytes(pass.BytesWritten, true)} written · read-back skipped`)}</div>`
      : `<div class="timeline-sub">${escapeHtml(`${formatBytes(pass.BytesWritten, true)} written · ${formatBytes(pass.BytesVerified, true)} read back · ${formatNumber(pass.Mismatches)} ${mismatchLabel}`)}</div>`)
    : '';

  return `
    <div class="timeline-item">
      <div class="timeline-rail">
        <span class="timeline-node ${nodeClass}">${nodeIcon}</span>
        ${lineHtml}
      </div>
      <div class="timeline-content">
        <div class="timeline-row">
          <span class="timeline-title">${escapeHtml(`${pass.Name} · ${patternLabel}`)}</span>
          <span>${escapeHtml(rightText)}</span>
        </div>
        <div class="timeline-track">${fillHtml}</div>
        ${statsLine}
      </div>
    </div>
  `;
}

function computeWipeRenderData(drive) {
  const prog = state.progress || createInitialProgress(drive, state.selectedMethod);
  const method = prog.Method || state.selectedMethod;
  const passes = Array.isArray(prog.Passes) && prog.Passes.length > 0
    ? prog.Passes
    : createInitialProgress(drive, method).Passes;

  const isSanitize = method === 'native_sanitize';
  const pct = Math.max(0, Math.min(100, Number(prog.OverallPercent) || 0));
  const pctLabel = pct > 0 && pct < 1 ? pct.toFixed(1) : String(Math.floor(pct));
  const headerTitle = isSanitize
    ? `Device-native sanitize · ${sanitizeMethodLabel(drive?.NativeSanitizeMethod)}`
    : `Wiping · Pass ${prog.CurrentPass || 1} of ${prog.TotalPasses || passes.length}`;
  const headerRight = isSanitize ? 'Firmware executing' : `${pctLabel}% overall`;

  const timelineHtml = passes
    .map((p, idx) => renderPassNode(p, idx, passes.length, method, prog))
    .join('');

  const elapsedText = formatDuration((prog.Elapsed || 0) / 1e9);
  const remainingText = isSanitize
    ? 'Managed by firmware'
    : (prog.Remaining > 0 ? formatDuration(prog.Remaining / 1e9) : 'Estimating…');
  const throughputText = isSanitize ? '—' : formatThroughput(prog.ThroughputBps);
  const offsetText = isSanitize ? 'Full media' : formatBytes(prog.CurrentOffset, true);
  const canCancel = Boolean(prog.CancelAllowed) && !isSanitize;

  return {
    method,
    isSanitize,
    headerTitle,
    headerRight,
    timelineHtml,
    elapsedText,
    remainingText,
    throughputText,
    offsetText,
    canCancel,
  };
}

function updateWipeScreenInPlace() {
  const titleEl = document.getElementById('wipe-header-title');
  const overallEl = document.getElementById('wipe-header-overall');
  const timelineEl = document.getElementById('wipe-timeline');
  const elapsedEl = document.getElementById('wipe-tel-elapsed');
  const remainingEl = document.getElementById('wipe-tel-remaining');
  const throughputEl = document.getElementById('wipe-tel-throughput');
  const offsetEl = document.getElementById('wipe-tel-offset');
  if (!titleEl || !overallEl || !timelineEl || !elapsedEl || !remainingEl || !throughputEl || !offsetEl) {
    return false;
  }

  const data = computeWipeRenderData(selectedDrive());
  titleEl.textContent = data.headerTitle;
  overallEl.textContent = data.headerRight;
  timelineEl.innerHTML = data.timelineHtml;
  elapsedEl.textContent = data.elapsedText;
  remainingEl.textContent = data.remainingText;
  throughputEl.textContent = data.throughputText;
  offsetEl.textContent = data.offsetText;

  const cancelBtn = document.getElementById('wipe-cancel-btn');
  if (cancelBtn) {
    cancelBtn.disabled = !(data.canCancel && !state.wipeCancelPrompt && !state.wipeCancelling);
  }
  return true;
}

function renderWipeScreen(drive) {
  const data = computeWipeRenderData(drive);

  const sanitizeNotice = data.isSanitize
    ? `<div class="notice notice--warning"><div class="notice-title">Firmware command in progress</div><div>Device-native sanitize executes inside the drive controller and cannot be safely cancelled once submitted.</div></div>`
    : '';

  const closeBlockedBanner = state.closeBlockedNotice
    ? `
      <div class="notice ${data.isSanitize ? '' : 'notice--warning'}" role="status">
        <div class="notice-title">${data.isSanitize ? 'Close blocked during firmware sanitize' : 'Close blocked while wipe is active'}</div>
        <div>${escapeHtml(state.closeBlockedNotice)}</div>
      </div>
    `
    : '';

  const cancelConfirmHtml = (!data.isSanitize && state.wipeCancelPrompt)
    ? `
      <div class="cancel-confirm-bar" role="alertdialog" aria-label="Confirm wipe cancellation">
        <div><strong>Stop wipe now?</strong> Stopping early leaves the drive partially overwritten and marks the result Inconclusive.</div>
        <div style="display:flex;gap:8px;flex:none">
          <button type="button" class="btn" data-action="dismiss-cancel-wipe" ${state.wipeCancelling ? 'disabled' : ''}>Continue Wiping</button>
          <button type="button" class="btn btn--danger" data-action="confirm-cancel-wipe" ${state.wipeCancelling ? 'disabled' : ''}>
            ${state.wipeCancelling ? 'Stopping…' : 'Stop Wipe'}
          </button>
        </div>
      </div>
    `
    : '';

  const cancelErrHtml = state.wipeCancelError
    ? `<div class="notice notice--danger">${escapeHtml(state.wipeCancelError)}</div>`
    : '';

  const footNote = data.isSanitize
    ? 'Device-native sanitize cannot be cancelled once submitted to firmware.'
    : 'Keep this PC on and the drive connected.';

  return {
    body: `
      <div class="progress-header">
        <h1 id="wipe-header-title" class="screen-heading">${escapeHtml(data.headerTitle)}</h1>
        <div id="wipe-header-overall" class="progress-overall">${escapeHtml(data.headerRight)}</div>
      </div>
      <div id="wipe-timeline" class="timeline">${data.timelineHtml}</div>
      ${sanitizeNotice}
      ${closeBlockedBanner}
      ${cancelConfirmHtml}
      ${cancelErrHtml}
      <div class="telemetry-grid">
        <div>
          <div class="telemetry-label">Elapsed</div>
          <div id="wipe-tel-elapsed" class="telemetry-value">${escapeHtml(data.elapsedText)}</div>
        </div>
        <div>
          <div class="telemetry-label">Remaining (est.)</div>
          <div id="wipe-tel-remaining" class="telemetry-value">${escapeHtml(data.remainingText)}</div>
        </div>
        <div>
          <div class="telemetry-label">Throughput</div>
          <div id="wipe-tel-throughput" class="telemetry-value">${escapeHtml(data.throughputText)}</div>
        </div>
        <div>
          <div class="telemetry-label">Current offset</div>
          <div id="wipe-tel-offset" class="telemetry-value">${escapeHtml(data.offsetText)}</div>
        </div>
      </div>
    `,
    footer: `
      <div class="footer-note">${escapeHtml(footNote)}</div>
      <button type="button" id="wipe-cancel-btn" class="btn" data-action="prompt-cancel-wipe" ${data.canCancel && !state.wipeCancelPrompt && !state.wipeCancelling ? '' : 'disabled'}>Cancel Wipe</button>
    `,
  };
}

function renderResultScreen() {
  const payload = state.lastPayload;
  const res = payload?.result;
  if (!res) {
    return {
      body: `<h1 class="screen-heading">No result available</h1>`,
      footer: `<div class="footer-note"></div><button type="button" class="btn btn--primary" data-action="done-result">Done</button>`,
    };
  }

  const { outcome, facts } = buildResultFacts(res);
  let pillClass = 'pill--inconclusive';
  let pillLabel = 'Inconclusive';
  if (outcome === 'completed') {
    pillClass = 'pill--completed';
    pillLabel = 'Completed';
  } else if (outcome === 'failed') {
    pillClass = 'pill--failed';
    pillLabel = 'Failed';
  }

  const factsHtml = facts
    .map((f) => `<div class="kv-key">${escapeHtml(f.k)}</div><div class="kv-val">${escapeHtml(f.v)}</div>`)
    .join('');

  return {
    body: `
      <div class="result-header">
        <span class="pill ${pillClass}">${escapeHtml(pillLabel)}</span>
        <h1 class="screen-heading">${escapeHtml(res.Headline || 'Wipe finished')}</h1>
      </div>
      <div class="result-summary">${escapeHtml(res.Summary || '')}</div>
      <div class="facts-grid">${factsHtml}</div>
      <div>
        <div class="section-label">Verification scope</div>
        <div>${escapeHtml(res.VerificationScope || '')}</div>
      </div>
    `,
    footer: `
      <div class="footer-note"></div>
      <button type="button" class="btn" data-action="view-report">View Report</button>
      <button type="button" class="btn btn--primary" data-action="done-result">Done</button>
    `,
  };
}

function renderReportScreen() {
  const report = state.lastPayload?.report;
  const rows = Array.isArray(report?.rows) ? report.rows : [];

  const rowsHtml = rows.map((row) => `
    <div class="report-key">${escapeHtml(row.key || '')}</div>
    <div class="report-val">${escapeHtml(row.value || '')}</div>
  `).join('');

  let noteClass = 'footer-note';
  if (state.reportNoticeKind === 'success') noteClass += ' footer-note--success';
  if (state.reportNoticeKind === 'error') noteClass += ' footer-note--error';

  return {
    body: `
      <div class="report-header">
        <h1 class="screen-heading">Wipe report</h1>
        <div class="report-filename">${escapeHtml(report?.filename || 'cleanslate-report.txt')}</div>
      </div>
      <div class="report-box">${rowsHtml}</div>
      <div class="report-footnote">The report records the drive serial number so the wipe can be matched to the asset.</div>
    `,
    footer: `
      <div class="${noteClass}">${escapeHtml(state.reportNotice)}</div>
      <button type="button" class="btn" data-action="back-to-result">Back</button>
      <button type="button" class="btn" data-action="copy-report">${state.copiedRecently ? 'Copied' : 'Copy'}</button>
      <button type="button" class="btn btn--primary" data-action="save-report" ${state.savingReport ? 'disabled' : ''}>
        ${state.savingReport ? 'Saving…' : 'Save Report…'}
      </button>
    `,
  };
}

function render() {
  const root = document.getElementById('app');
  if (!root) {
    return;
  }

  if (state.screen === 'boot') {
    root.innerHTML = `
      <div class="boot-screen">
        <div class="accent-bar"></div>
        <div class="boot-title">Starting Clean Slate…</div>
      </div>
    `;
    return;
  }

  if (state.screen === 'gate') {
    root.innerHTML = renderGateScreen();
    return;
  }

  const railEl = root.querySelector('.rail-list');
  const bodyEl = root.querySelector('.pane-body');
  const reportEl = root.querySelector('.report-box');
  const prevRailScroll = railEl ? railEl.scrollTop : 0;
  const prevBodyScroll = bodyEl ? bodyEl.scrollTop : 0;
  const prevReportScroll = reportEl ? reportEl.scrollTop : 0;

  const drive = selectedDrive();
  const showBanner = state.screen === 'method' || state.screen === 'confirm' || state.screen === 'wipe' || state.screen === 'result';

  let content = { body: '', footer: '' };
  if (state.screen === 'target') {
    content = renderTargetScreen(drive);
  } else if (state.screen === 'method') {
    content = renderMethodScreen(drive);
  } else if (state.screen === 'confirm') {
    content = renderConfirmScreen(drive);
  } else if (state.screen === 'wipe') {
    content = renderWipeScreen(drive);
  } else if (state.screen === 'result') {
    content = renderResultScreen();
  } else if (state.screen === 'report') {
    content = renderReportScreen();
  }

  root.innerHTML = `
    <div class="shell">
      ${renderRail()}
      <section class="pane" aria-label="Workspace">
        ${renderBreadcrumbs()}
        ${renderHostAndGlobalBanners()}
        ${showBanner ? renderTargetBanner(state.screen === 'result' && state.lastPayload?.drive ? state.lastPayload.drive : drive) : ''}
        <div class="pane-body">${content.body}</div>
        <footer class="pane-footer">${content.footer}</footer>
      </section>
    </div>
  `;

  const nextRailEl = root.querySelector('.rail-list');
  const nextBodyEl = root.querySelector('.pane-body');
  const nextReportEl = root.querySelector('.report-box');
  if (nextRailEl) nextRailEl.scrollTop = prevRailScroll;
  if (nextBodyEl) nextBodyEl.scrollTop = prevBodyScroll;
  if (nextReportEl) nextReportEl.scrollTop = prevReportScroll;
}

async function scanDrives() {
  const api = appApi();
  if (!api) {
    return;
  }
  clearCopyTimer();
  const prevDrive = selectedDrive();
  state.scanning = true;
  state.scanError = '';
  render();

  try {
    const res = await api.ScanDrives();
    const drives = Array.isArray(res?.drives) ? res.drives : [];
    const globalBlockReason = res?.globalBlockReason || '';
    state.scanResult = {
      drives,
      globalBlockReason,
      mappedVolumeCount: res?.mappedVolumeCount || 0,
      scannedAt: res?.scannedAt || '',
    };

    const reconciled = reconcileScanSelection(drives, {
      screen: state.screen,
      selectedDiskNumber: state.selectedDiskNumber,
      selectedMethod: state.selectedMethod,
      prevDrive,
      globalBlockReason,
    });
    state.selectedDiskNumber = reconciled.selectedDiskNumber;
    state.screen = reconciled.screen;
    state.selectedMethod = reconciled.selectedMethod;
    if (reconciled.resetFromMethod) {
      state.activeDrive = null;
    }
  } catch (err) {
    state.scanError = errorMessage(err);
  } finally {
    state.scanning = false;
    render();
  }
}

async function runSafetyChecks() {
  const api = appApi();
  let drive = selectedDrive();
  if (!api || !drive || !state.selectedMethod) {
    return;
  }

  const isRetry = state.screen === 'confirm';
  const reqId = ++preFlightReqId;
  state.preFlightLoading = true;
  state.preFlightError = '';
  state.preFlight = null;
  state.activeDrive = drive;
  state.confirmed = false;
  state.startError = '';
  state.screen = 'confirm';
  render();

  try {
    if (isRetry) {
      const scanRes = await api.ScanDrives();
      if (reqId !== preFlightReqId || state.screen !== 'confirm') {
        return;
      }
      const drives = Array.isArray(scanRes?.drives) ? scanRes.drives : [];
      const globalBlockReason = scanRes?.globalBlockReason || '';
      state.scanResult = {
        drives,
        globalBlockReason,
        mappedVolumeCount: scanRes?.mappedVolumeCount || 0,
        scannedAt: scanRes?.scannedAt || '',
      };

      const refreshed = drives.find((d) => sameStableIdentity(d, drive)) || null;
      if (!refreshed) {
        const reconciled = reconcileScanSelection(drives, {
          screen: 'target',
          selectedDiskNumber: state.selectedDiskNumber,
          selectedMethod: '',
          prevDrive: drive,
          globalBlockReason,
        });
        state.selectedDiskNumber = reconciled.selectedDiskNumber;
        state.activeDrive = null;
        state.selectedMethod = '';
        state.preFlight = null;
        state.preFlightError = '';
        state.startError = '';
        state.confirmed = false;
        state.scanError = '';
        state.screen = 'target';
        return;
      }
      drive = refreshed;
      state.selectedDiskNumber = refreshed.DiskNumber;
      state.activeDrive = refreshed;
    }

    const resp = await api.RunSafetyChecks(drive.DiskNumber, state.selectedMethod);
    if (reqId !== preFlightReqId || state.screen !== 'confirm') {
      if (resp?.passed) {
        try {
          await api.CancelPreFlight();
        } catch {
          // Ignore defensive cleanup error on superseded pre-flight call.
        }
      }
      return;
    }
    state.preFlight = resp;
    if (resp?.drive && (resp.drive.DevicePath || resp.drive.Identity?.CapacityBytes)) {
      state.activeDrive = resp.drive;
    }
    if (!resp?.passed && resp?.error) {
      state.preFlightError = resp.error;
    }
  } catch (err) {
    if (reqId !== preFlightReqId || state.screen !== 'confirm') {
      return;
    }
    state.preFlightError = errorMessage(err);
  } finally {
    if (reqId === preFlightReqId) {
      state.preFlightLoading = false;
      render();
    }
  }
}

async function cancelPreFlight() {
  const reqToken = ++preFlightReqId;
  state.preFlightLoading = false;
  state.preFlight = null;
  state.preFlightError = '';
  state.confirmed = false;
  state.startError = '';

  const prevActive = state.activeDrive;
  state.activeDrive = null;
  const drives = state.scanResult?.drives || [];
  const currentSlot = drives.find((d) => d.DiskNumber === state.selectedDiskNumber) || null;
  const relocated = Boolean(
    prevActive && (
      prevActive.DiskNumber !== state.selectedDiskNumber ||
      !currentSlot ||
      !sameStableIdentity(currentSlot, prevActive)
    )
  );
  if (prevActive) {
    const matched = drives.find((d) => sameStableIdentity(d, prevActive)) || null;
    if (matched) {
      state.selectedDiskNumber = matched.DiskNumber;
    } else if (!currentSlot) {
      state.selectedDiskNumber = drives[0] ? drives[0].DiskNumber : null;
    }
  }

  state.screen = 'method';
  render();

  const api = appApi();
  if (api) {
    try {
      await api.CancelPreFlight();
    } catch {
      // Ignore error when releasing or returning to method view.
    }
    if (relocated && reqToken === preFlightReqId && state.screen === 'method') {
      await scanDrives();
    }
  }
}

async function startWipe() {
  const api = appApi();
  const drive = state.activeDrive || (state.preFlight?.drive?.Identity?.Model ? state.preFlight.drive : selectedDrive());
  if (!api || !drive || !canStartWipe(state.preFlight, state.confirmed) || state.wipeStarting) {
    return;
  }

  const summary = buildConfirmationSummary(drive, state.selectedMethod);
  state.wipeStarting = true;
  state.startError = '';
  state.wipeCancelPrompt = false;
  state.wipeCancelling = false;
  state.wipeCancelError = '';
  state.closeBlockedNotice = '';
  state.progress = createInitialProgress(drive, state.selectedMethod);
  render();

  try {
    await api.StartWipe(summary.request);
    if (state.screen === 'confirm') {
      state.screen = 'wipe';
    }
  } catch (err) {
    state.startError = errorMessage(err);
    state.progress = null;
    state.preFlight = invalidatePreFlight(state.preFlight);
    state.confirmed = false;
  } finally {
    state.wipeStarting = false;
    render();
  }
}

async function confirmCancelWipe() {
  const api = appApi();
  if (!api || state.wipeCancelling) {
    return;
  }
  state.wipeCancelling = true;
  state.wipeCancelError = '';
  render();

  try {
    await api.CancelWipe();
    state.wipeCancelPrompt = false;
    state.closeBlockedNotice = '';
  } catch (err) {
    state.wipeCancelError = errorMessage(err);
  } finally {
    state.wipeCancelling = false;
    render();
  }
}

async function copyReport() {
  const api = appApi();
  if (!api) {
    return;
  }
  try {
    await api.CopyReport();
    clearCopyTimer();
    state.copiedRecently = true;
    state.reportNotice = 'Copied report to clipboard.';
    state.reportNoticeKind = 'success';
    copyTimerId = setTimeout(() => {
      copyTimerId = null;
      state.copiedRecently = false;
      if (state.screen === 'report') {
        render();
      }
    }, 2500);
  } catch (err) {
    state.reportNotice = `Copy failed: ${errorMessage(err)}`;
    state.reportNoticeKind = 'error';
  }
  render();
}

async function saveReport() {
  const api = appApi();
  if (!api || state.savingReport) {
    return;
  }
  state.savingReport = true;
  state.reportNotice = '';
  state.reportNoticeKind = '';
  render();

  try {
    const savedPath = await api.SaveReport();
    if (savedPath) {
      state.reportNotice = `Saved to ${savedPath}`;
      state.reportNoticeKind = 'success';
    }
  } catch (err) {
    state.reportNotice = `Save failed: ${errorMessage(err)}`;
    state.reportNoticeKind = 'error';
  } finally {
    state.savingReport = false;
    render();
  }
}

function wireEvents() {
  const root = document.getElementById('app');
  if (!root) {
    return;
  }

  root.addEventListener('click', async (event) => {
    const target = event.target.closest('[data-action]');
    if (!target || target.disabled) {
      return;
    }
    const action = target.dataset.action;

    switch (action) {
      case 'quit':
        appApi()?.Quit();
        break;
      case 'relaunch-elevated': {
        const api = appApi();
        if (!api || state.relaunching) break;
        state.relaunching = true;
        state.gateError = '';
        render();
        try {
          await api.RelaunchElevated();
        } catch (err) {
          state.gateError = errorMessage(err);
          state.relaunching = false;
          render();
        }
        break;
      }
      case 'rescan':
        if (!isRailLocked()) {
          await scanDrives();
        }
        break;
      case 'select-drive': {
        if (isRailLocked()) break;
        const disk = Number(target.dataset.disk);
        if (Number.isFinite(disk)) {
          clearCopyTimer();
          preFlightReqId += 1;
          state.selectedDiskNumber = disk;
          state.activeDrive = null;
          state.screen = 'target';
          state.selectedMethod = '';
          state.preFlight = null;
          state.preFlightError = '';
          state.confirmed = false;
          state.startError = '';
          render();
        }
        break;
      }
      case 'to-method': {
        const drive = selectedDrive();
        if (!drive) break;
        clearCopyTimer();
        state.selectedMethod = defaultMethodForDrive(drive);
        state.screen = 'method';
        render();
        break;
      }
      case 'select-method': {
        const method = target.dataset.method || '';
        const cards = deriveMethodCards(selectedDrive());
        if (cards.some((c) => c.id === method && c.enabled)) {
          state.selectedMethod = method;
          render();
        }
        break;
      }
      case 'back-to-target':
        clearCopyTimer();
        state.activeDrive = null;
        state.screen = 'target';
        render();
        break;
      case 'run-checks':
        await runSafetyChecks();
        break;
      case 'cancel-preflight':
        await cancelPreFlight();
        break;
      case 'start-wipe':
        await startWipe();
        break;
      case 'prompt-cancel-wipe':
        state.wipeCancelPrompt = true;
        render();
        break;
      case 'dismiss-cancel-wipe':
        state.wipeCancelPrompt = false;
        state.closeBlockedNotice = '';
        render();
        break;
      case 'confirm-cancel-wipe':
        await confirmCancelWipe();
        break;
      case 'view-report':
        clearCopyTimer();
        state.reportNotice = '';
        state.reportNoticeKind = '';
        state.screen = 'report';
        render();
        break;
      case 'back-to-result':
        clearCopyTimer();
        state.screen = 'result';
        render();
        break;
      case 'done-result':
        clearCopyTimer();
        state.lastPayload = null;
        state.progress = null;
        state.preFlight = null;
        state.activeDrive = null;
        state.closeBlockedNotice = '';
        state.confirmed = false;
        state.selectedMethod = '';
        state.screen = 'target';
        await scanDrives();
        break;
      case 'copy-report':
        await copyReport();
        break;
      case 'save-report':
        await saveReport();
        break;
      default:
        break;
    }
  });

  root.addEventListener('change', (event) => {
    const checkbox = event.target;
    if (checkbox && checkbox.id === 'confirm-wipe-checkbox') {
      state.confirmed = Boolean(checkbox.checked);
      const box = checkbox.nextElementSibling;
      if (box) {
        box.innerHTML = state.confirmed ? SVG_CHECK_WHITE : '';
      }
      const wipeBtn = document.getElementById('wipe-drive-btn');
      if (wipeBtn) {
        wipeBtn.disabled = !canStartWipe(state.preFlight, state.confirmed) || state.wipeStarting;
      }
    }
  });
}

function wireWailsEvents() {
  const rt = runtimeApi();
  if (!rt || typeof rt.EventsOn !== 'function') {
    return;
  }

  rt.EventsOn('wipe:progress', (progress) => {
    if (state.screen !== 'wipe' && !state.wipeStarting) {
      return;
    }
    state.progress = progress;
    if (state.screen === 'wipe' && updateWipeScreenInPlace()) {
      return;
    }
    render();
  });

  rt.EventsOn('wipe:close-blocked', (payload) => {
    if (state.screen !== 'wipe' && !state.wipeStarting) {
      return;
    }
    const cancelAllowed = Boolean(payload?.cancelAllowed) && state.selectedMethod !== 'native_sanitize';
    if (cancelAllowed) {
      state.closeBlockedNotice = payload?.message || 'Close blocked while a wipe is running. Cancel the wipe first or wait for completion.';
      state.wipeCancelPrompt = true;
    } else {
      state.closeBlockedNotice = payload?.message || 'Device-native sanitize cannot be interrupted or closed once submitted to drive firmware. Wait for firmware completion.';
      state.wipeCancelPrompt = false;
    }
    if (state.screen === 'wipe') {
      render();
    }
  });

  rt.EventsOn('wipe:complete', (payload) => {
    if (state.screen !== 'wipe' && !state.wipeStarting) {
      return;
    }
    clearCopyTimer();
    state.lastPayload = payload;
    state.wipeStarting = false;
    state.wipeCancelPrompt = false;
    state.wipeCancelling = false;
    state.wipeCancelError = '';
    state.closeBlockedNotice = '';
    state.activeDrive = null;
    state.preFlight = null;
    state.confirmed = false;
    state.screen = 'result';
    render();
  });
}

async function init() {
  wireEvents();
  wireWailsEvents();

  const api = appApi();
  if (!api) {
    state.startup = {
      elevated: false,
      host: {
        OSName: 'Windows',
        Arch: 'amd64',
        SupportedOS: false,
        BlockReason: 'Clean Slate desktop backend runtime is not available outside the Wails window.',
      },
      toolVersion: 'Clean Slate 1.0.0',
    };
    state.screen = 'gate';
    render();
    return;
  }

  try {
    const startup = await api.GetStartupState();
    state.startup = startup;
    if (!startup?.host?.SupportedOS || !startup?.elevated) {
      state.screen = 'gate';
      render();
      return;
    }
    state.screen = 'target';
    render();
    await scanDrives();
  } catch (err) {
    state.gateError = errorMessage(err);
    state.screen = 'gate';
    render();
  }
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init, { once: true });
} else {
  init();
}
