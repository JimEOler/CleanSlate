const EFFECTIVE_OVERWRITE_BPS = 77_500_000;
const EFFECTIVE_FAST_WIPE_BPS = 150_000_000;
const EFFECTIVE_USB_HDD_OVERWRITE_BPS = 45_000_000;
const EFFECTIVE_USB_HDD_FAST_BPS = 100_000_000;
const EFFECTIVE_USB_FLASH_OVERWRITE_BPS = 8_000_000;
const EFFECTIVE_USB_FLASH_FAST_BPS = 15_000_000;

export const STEP_NAMES = ['Target', 'Method', 'Confirm', 'Wipe', 'Report'];

export function escapeHtml(value) {
  if (value === null || value === undefined) {
    return '';
  }
  return String(value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function formatNumber(value) {
  if (!Number.isFinite(value)) {
    return '0';
  }
  const truncated = Math.trunc(value);
  return truncated.toString().replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}

export function formatBytes(bytes, fixedDecimals = false) {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return '0 B';
  }
  const units = [
    { threshold: 1e12, suffix: 'TB' },
    { threshold: 1e9, suffix: 'GB' },
    { threshold: 1e6, suffix: 'MB' },
    { threshold: 1e3, suffix: 'KB' },
  ];
  for (const unit of units) {
    if (bytes >= unit.threshold) {
      const scaled = bytes / unit.threshold;
      const text = fixedDecimals
        ? scaled.toFixed(2)
        : scaled.toFixed(2).replace(/\.?0+$/, '');
      return `${text} ${unit.suffix}`;
    }
  }
  return `${Math.round(bytes)} B`;
}

export function formatBinaryBytes(bytes) {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return '0 B';
  }
  const units = [
    { threshold: 1024 ** 4, suffix: 'TiB' },
    { threshold: 1024 ** 3, suffix: 'GiB' },
    { threshold: 1024 ** 2, suffix: 'MiB' },
    { threshold: 1024, suffix: 'KiB' },
  ];
  for (const unit of units) {
    if (bytes >= unit.threshold) {
      const scaled = bytes / unit.threshold;
      const text = scaled.toFixed(2).replace(/\.?0+$/, '');
      return `${text} ${unit.suffix}`;
    }
  }
  return `${Math.round(bytes)} B`;
}

export function formatDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds < 0) {
    return '—';
  }
  const total = Math.round(seconds);
  if (total < 60) {
    return `${total} s`;
  }
  const hours = Math.floor(total / 3600);
  const mins = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  if (hours > 0) {
    return `${hours} h ${String(mins).padStart(2, '0')} m`;
  }
  return `${mins} m ${String(secs).padStart(2, '0')} s`;
}

export function formatApproxDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    return '';
  }
  if (seconds < 60) {
    return 'about < 1 m';
  }
  if (seconds < 3600) {
    return `about ${Math.max(1, Math.round(seconds / 60))} m`;
  }
  const totalMins = Math.round(seconds / 60);
  const hours = Math.floor(totalMins / 60);
  const mins = totalMins % 60;
  if (hours < 10 && mins >= 10) {
    return `about ${hours} h ${mins} m`;
  }
  return `about ${Math.max(1, Math.round(seconds / 3600))} h`;
}

export function formatThroughput(bps) {
  if (!Number.isFinite(bps) || bps <= 0) {
    return '—';
  }
  if (bps >= 1e9) {
    return `${(bps / 1e9).toFixed(2).replace(/\.?0+$/, '')} GB/s`;
  }
  if (bps >= 1e6) {
    const mbps = bps / 1e6;
    const text = mbps >= 10 ? String(Math.round(mbps)) : mbps.toFixed(1).replace(/\.0$/, '');
    return `${text} MB/s`;
  }
  if (bps >= 1e3) {
    return `${Math.round(bps / 1e3)} KB/s`;
  }
  return `${Math.round(bps)} B/s`;
}

export function estimateOverwriteSeconds(capacityBytes, passes, fast = false, drive = null) {
  if (!Number.isFinite(capacityBytes) || capacityBytes <= 0) {
    return 0;
  }
  if (!Number.isFinite(passes) || passes <= 0) {
    return 0;
  }
  const media = drive?.Identity?.Media || '';
  const isUSB = Boolean(drive?.IsUSB || drive?.Identity?.Bus === 'USB');
  let bps;
  if (media === 'Removable Flash') {
    bps = fast ? EFFECTIVE_USB_FLASH_FAST_BPS : EFFECTIVE_USB_FLASH_OVERWRITE_BPS;
  } else if (isUSB) {
    bps = fast ? EFFECTIVE_USB_HDD_FAST_BPS : EFFECTIVE_USB_HDD_OVERWRITE_BPS;
  } else {
    bps = fast ? EFFECTIVE_FAST_WIPE_BPS : EFFECTIVE_OVERWRITE_BPS;
  }
  return Math.max(1, Math.round((capacityBytes * passes) / bps));
}

export function displaySerial(drive) {
  const serial = (drive?.Identity?.Serial || '').trim();
  if (serial) {
    return serial;
  }
  return (drive?.Identity?.UniqueID || '').trim();
}

export function sanitizeMethodLabel(method) {
  switch (method) {
    case 'block_erase':
      return 'NVMe Block Erase';
    case 'crypto_erase':
      return 'NVMe Crypto Erase';
    case 'default':
      return 'NVMe Default Sanitize';
    case 'sata_default':
      return 'SATA Sanitize';
    default:
      return 'Device-native sanitize';
  }
}

export function methodDisplayTitle(method) {
  switch (method) {
    case 'fast':
      return 'Fast wipe · Single-pass overwrite (no read-back)';
    case 'level1':
      return 'Level 1 · Single-pass overwrite';
    case 'level2':
      return 'Level 2 · Legacy three-pass overwrite';
    case 'native_sanitize':
      return 'Device-native sanitize';
    default:
      return String(method || 'Unknown method');
  }
}

export function getRemovableFlashNotice(drive) {
  if (drive?.Identity?.Media !== 'Removable Flash') {
    return null;
  }
  return {
    title: 'USB flash wear-leveling limitation',
    body: 'Host overwrite writes and reads back all host-addressable LBAs, but wear-leveled blocks, spare blocks, and controller-remapped areas on removable flash media cannot be accessed or verified.',
  };
}

export function deriveMethodCards(drive) {
  const media = drive?.Identity?.Media || 'Unknown';
  const eligibility = drive?.Eligibility || 'blocked';
  const capacityBytes = drive?.Identity?.CapacityBytes || 0;
  const blockReasons = Array.isArray(drive?.BlockReasons) ? drive.BlockReasons : [];
  const blockFallback = blockReasons[0] || 'This drive is not eligible for wiping.';

  const overwriteEligible = Boolean(drive) && eligibility === 'eligible_overwrite' && (media === 'HDD' || media === 'Removable Flash');
  const sanitizeEligible = Boolean(drive) &&
    eligibility === 'eligible_native_sanitize' &&
    Boolean(drive?.NativeSanitizeSupported) &&
    (media === 'SSD' || media === 'NVMe');

  let overwriteDisabledReason = '';
  if (!overwriteEligible) {
    if (!drive) {
      overwriteDisabledReason = 'No drive selected.';
    } else if (eligibility === 'protected' || eligibility === 'blocked') {
      overwriteDisabledReason = blockFallback;
    } else if (media === 'SSD' || media === 'NVMe') {
      overwriteDisabledReason = 'Not available for SSD or NVMe media. Overwrite is restricted to magnetic HDDs; use Device-native sanitize.';
    } else {
      overwriteDisabledReason = blockFallback;
    }
  }

  let sanitizeDisabledReason = '';
  if (!sanitizeEligible) {
    if (!drive) {
      sanitizeDisabledReason = 'No drive selected.';
    } else if (media === 'HDD') {
      sanitizeDisabledReason = 'Not available for this drive: magnetic HDD. Use an overwrite level.';
    } else if (media === 'Removable Flash') {
      sanitizeDisabledReason = 'Not available for removable USB flash drives. Use an overwrite level.';
    } else if (eligibility === 'protected') {
      sanitizeDisabledReason = blockFallback;
    } else if (drive?.NativeSanitizeNote) {
      sanitizeDisabledReason = drive.NativeSanitizeNote;
    } else {
      sanitizeDisabledReason = blockFallback;
    }
  }

  const flashOverwriteNote = overwriteEligible && media === 'Removable Flash'
    ? 'Host-addressable LBAs only: wear-leveled and spare flash blocks outside host-visible LBAs cannot be accessed or verified.'
    : '';

  const fastSeconds = estimateOverwriteSeconds(capacityBytes, 1, true, drive);
  const l1Seconds = estimateOverwriteSeconds(capacityBytes, 1, false, drive);
  const l2Seconds = estimateOverwriteSeconds(capacityBytes, 3, false, drive);

  return [
    {
      id: 'fast',
      title: 'Fast wipe · Single-pass overwrite (no read-back)',
      description: 'One pass of 0x00 across the addressable area, flushed at completion. Skips read-back verification for faster wiping (~2–4× faster).',
      passesText: overwriteEligible ? '1 pass (fast)' : 'Unavailable',
      etaText: overwriteEligible ? formatApproxDuration(fastSeconds) : '',
      note: flashOverwriteNote,
      enabled: overwriteEligible,
      disabledReason: overwriteDisabledReason,
    },
    {
      id: 'level1',
      title: 'Level 1 · Single-pass overwrite',
      description: 'One pass of 0x00 across the addressable area, with full read-back comparison.',
      passesText: overwriteEligible ? '1 pass' : 'Unavailable',
      etaText: overwriteEligible ? formatApproxDuration(l1Seconds) : '',
      note: flashOverwriteNote,
      enabled: overwriteEligible,
      disabledReason: overwriteDisabledReason,
    },
    {
      id: 'level2',
      title: 'Level 2 · Legacy three-pass overwrite',
      description: 'Pass 1: 0x00. Pass 2: 0xFF. Pass 3: random data. Each pass is read back and compared. This is a legacy profile. It is not a certification and is not required by current NIST guidance.',
      passesText: overwriteEligible ? '3 passes' : 'Unavailable',
      etaText: overwriteEligible ? formatApproxDuration(l2Seconds) : '',
      note: flashOverwriteNote,
      enabled: overwriteEligible,
      disabledReason: overwriteDisabledReason,
    },
    {
      id: 'native_sanitize',
      title: 'Device-native sanitize',
      description: 'ATA Secure Erase or NVMe Sanitize, run by the drive firmware. For SSD and NVMe drives.',
      passesText: sanitizeEligible ? 'Firmware' : 'Unavailable',
      etaText: sanitizeEligible ? sanitizeMethodLabel(drive?.NativeSanitizeMethod) : '',
      note: sanitizeEligible ? (drive?.NativeSanitizeNote || '') : '',
      enabled: sanitizeEligible,
      disabledReason: sanitizeDisabledReason,
    },
  ];
}

export function defaultMethodForDrive(drive) {
  const cards = deriveMethodCards(drive);
  const verifiedDefault = cards.find((card) => card.enabled && card.id === 'level1');
  if (verifiedDefault) {
    return verifiedDefault.id;
  }
  const firstEnabled = cards.find((card) => card.enabled);
  return firstEnabled ? firstEnabled.id : '';
}

export function canStartWipe(preFlight, confirmed) {
  if (confirmed !== true || !preFlight || preFlight.passed !== true) {
    return false;
  }
  if (!Array.isArray(preFlight.checks) || preFlight.checks.length !== 5) {
    return false;
  }
  if (!preFlight.checks.every((check) => Boolean(check && check.Passed === true))) {
    return false;
  }
  if (preFlight.drive && preFlight.drive.Eligibility) {
    const elig = preFlight.drive.Eligibility;
    if (elig !== 'eligible_overwrite' && elig !== 'eligible_native_sanitize') {
      return false;
    }
  }
  return true;
}

export function formatVolumeDisplayName(vol) {
  const mountPoint = (vol?.MountPoint || '').trim().replace(/\\+$/, '');
  const label = (vol?.Label || '').trim();
  const role = (vol?.Role || '').trim();
  if (mountPoint) {
    return label ? `${mountPoint} ${label}` : `${mountPoint} (no label)`;
  }
  if (label) {
    return label;
  }
  if (role) {
    return role;
  }
  return (vol?.GUID || '').trim() || 'Partition';
}

export function buildConfirmationSummary(drive, method) {
  const model = (drive?.Identity?.Model || '').trim() || 'Unknown Drive';
  const capacityBytes = drive?.Identity?.CapacityBytes || 0;
  const capacityText = formatBytes(capacityBytes);
  const serialOrUniqueId = displaySerial(drive);
  const serialText = serialOrUniqueId || 'Unavailable';
  const methodTitle = methodDisplayTitle(method);

  const volumes = Array.isArray(drive?.Volumes) ? drive.Volumes : [];
  const affectedVolumes = volumes.map((vol) => formatVolumeDisplayName(vol));

  let volumeClause = 'which currently has 0 mounted volumes.';
  if (affectedVolumes.length === 1) {
    volumeClause = `including volume ${affectedVolumes[0]}.`;
  } else if (affectedVolumes.length > 1) {
    volumeClause = `including volumes ${affectedVolumes.join(', ')}.`;
  }

  const foreignOSPartitions = Array.isArray(drive?.ForeignOSPartitions)
    ? drive.ForeignOSPartitions.filter((item) => Boolean(item && String(item).trim()))
    : [];

  let foreignWarningText = '';
  if (foreignOSPartitions.length > 0) {
    foreignWarningText = `Inactive/foreign OS partitions detected on this drive: ${foreignOSPartitions.join(', ')}. Confirm this retired OS drive is safe to erase.`;
  }

  const flashNotice = getRemovableFlashNotice(drive);
  const flashWarningText = flashNotice ? flashNotice.body : '';

  return {
    method,
    methodTitle,
    model,
    capacityBytes,
    capacityText,
    serialOrUniqueId,
    affectedVolumes,
    foreignOSPartitions,
    warningText: `${methodTitle} will destroy all data on this physical drive, ${volumeClause}`,
    foreignWarningText,
    flashWarningText,
    checkboxLabel: `I confirm that ${model}, ${capacityText}, serial ${serialText} is the drive I intend to erase.`,
    request: {
      diskNumber: drive?.DiskNumber ?? 0,
      method,
      confirmModel: drive?.Identity?.Model || '',
      confirmCapacityBytes: capacityBytes,
      confirmSerialOrUniqueId: serialOrUniqueId,
      confirmed: true,
    },
  };
}

export function formatBusMediaShort(drive) {
  const bus = (drive?.Identity?.Bus || 'Unknown').trim();
  const media = (drive?.Identity?.Media || 'Unknown').trim();
  const location = drive?.IsUSB || bus === 'USB' ? 'USB' : 'Internal';

  let busPart = bus;
  if (bus === 'NVMe' && media === 'NVMe') {
    busPart = 'NVMe SSD';
  } else if (bus === 'USB' || drive?.IsUSB) {
    busPart = bus !== 'USB' && bus !== 'Unknown' ? `${bus} ${media}` : media === 'Unknown' ? 'Unknown media' : media;
  } else {
    busPart = bus !== 'Unknown' ? `${bus} ${media}` : media;
  }

  return `${busPart} · ${location}`;
}

export function formatHostBadge(host) {
  if (!host) {
    return 'Windows 11 x64';
  }
  const osName = host.OSName || 'Windows';
  const arch = (host.Arch || '').toLowerCase() === 'amd64' ? 'x64' : (host.Arch || 'unknown');
  const cpu = host.IsAMD ? 'AMD' : (host.CPUVendor || 'Unknown CPU');
  return `${osName} ${arch} · ${cpu}`;
}

export function createInitialProgress(drive, method) {
  const totalBytes = drive?.Identity?.CapacityBytes || 0;
  let passes = [];
  if (method === 'level1') {
    passes = [{ Index: 1, Name: 'Pass 1', Pattern: '0x00', State: 'pending', BytesWritten: 0, BytesVerified: 0, Mismatches: 0, Duration: 0 }];
  } else if (method === 'level2') {
    passes = [
      { Index: 1, Name: 'Pass 1', Pattern: '0x00', State: 'pending', BytesWritten: 0, BytesVerified: 0, Mismatches: 0, Duration: 0 },
      { Index: 2, Name: 'Pass 2', Pattern: '0xFF', State: 'pending', BytesWritten: 0, BytesVerified: 0, Mismatches: 0, Duration: 0 },
      { Index: 3, Name: 'Pass 3', Pattern: 'crypto/rand', State: 'pending', BytesWritten: 0, BytesVerified: 0, Mismatches: 0, Duration: 0 },
    ];
  } else if (method === 'native_sanitize') {
    passes = [
      {
        Index: 1,
        Name: 'Device-native sanitize',
        Pattern: sanitizeMethodLabel(drive?.NativeSanitizeMethod),
        State: 'running',
        BytesWritten: 0,
        BytesVerified: 0,
        Mismatches: 0,
        Duration: 0,
      },
    ];
  }

  return {
    Method: method,
    CurrentPass: 1,
    TotalPasses: passes.length || 1,
    OverallPercent: 0,
    PassPercent: 0,
    Passes: passes,
    Elapsed: 0,
    Remaining: 0,
    ThroughputBps: 0,
    CurrentOffset: 0,
    TotalBytes: totalBytes,
    CancelAllowed: method !== 'native_sanitize',
    StatusText: method === 'native_sanitize' ? 'Submitting device-native sanitize to drive firmware…' : 'Starting overwrite…',
  };
}

export function formatIsoTimestamp(iso) {
  if (!iso) {
    return 'Unavailable';
  }
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return String(iso);
  }
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function sameStableIdentity(driveA, driveB) {
  const idA = driveA?.Identity;
  const idB = driveB?.Identity;
  if (!idA || !idB) {
    return false;
  }
  const sSer = (idA.Serial || '').trim();
  const oSer = (idB.Serial || '').trim();
  const sUID = (idA.UniqueID || '').trim();
  const oUID = (idB.UniqueID || '').trim();
  if ((!sSer && !sUID) || (!oSer && !oUID)) {
    return false;
  }
  if (sSer.toLowerCase() !== oSer.toLowerCase() || sUID.toLowerCase() !== oUID.toLowerCase()) {
    return false;
  }
  if ((idA.Model || '').trim() !== (idB.Model || '').trim()) {
    return false;
  }
  if (!idA.CapacityBytes || idA.CapacityBytes !== idB.CapacityBytes) {
    return false;
  }
  if (idA.Bus !== idB.Bus || idA.Media !== idB.Media) {
    return false;
  }
  return true;
}

export function reconcileScanSelection(drives, opts) {
  const list = Array.isArray(drives) ? drives : [];
  const screen = opts?.screen || 'target';
  const selectedDiskNumber = opts?.selectedDiskNumber ?? null;
  const selectedMethod = opts?.selectedMethod || '';
  const prevDrive = opts?.prevDrive || null;
  const globalBlockReason = (opts?.globalBlockReason || '').trim();

  const existingAtSlot = list.find((d) => d.DiskNumber === selectedDiskNumber) || null;
  const matchedByIdentity = prevDrive ? (list.find((d) => sameStableIdentity(d, prevDrive)) || null) : null;

  let nextDiskNumber = null;
  if (matchedByIdentity) {
    nextDiskNumber = matchedByIdentity.DiskNumber;
  } else if (existingAtSlot) {
    nextDiskNumber = existingAtSlot.DiskNumber;
  } else {
    const preferred = list.find((d) => d.Eligibility === 'eligible_overwrite' || d.Eligibility === 'eligible_native_sanitize') || list[0];
    nextDiskNumber = preferred ? preferred.DiskNumber : null;
  }

  let nextScreen = screen;
  let nextMethod = selectedMethod;
  let resetFromMethod = false;

  if (screen === 'method') {
    const identityMatchesInSlot = Boolean(existingAtSlot && prevDrive && sameStableIdentity(existingAtSlot, prevDrive));
    const methodStillEnabled = Boolean(
      identityMatchesInSlot &&
      !globalBlockReason &&
      deriveMethodCards(existingAtSlot).some((c) => c.enabled && c.id === selectedMethod)
    );
    if (!identityMatchesInSlot || !methodStillEnabled) {
      nextScreen = 'target';
      nextMethod = '';
      resetFromMethod = true;
    }
  }

  return {
    screen: nextScreen,
    selectedDiskNumber: nextDiskNumber,
    selectedMethod: nextMethod,
    resetFromMethod,
  };
}

export function invalidatePreFlight(preFlight) {
  if (!preFlight) {
    return { passed: false, checks: [] };
  }
  return {
    ...preFlight,
    passed: false,
    checks: [],
  };
}

export function getVolumeLockGuidance(preFlight, preFlightError, startError, drive) {
  const checks = Array.isArray(preFlight?.checks) ? preFlight.checks : [];
  const lockCheckFailed = checks.some(
    (c) => !c.Passed && /lock|dismount/i.test(`${c.Name || ''} ${c.Error || ''} ${c.Detail || ''}`)
  );
  const combinedErr = `${preFlightError || ''} ${preFlight?.error || ''} ${startError || ''}`;
  const mentionsLock = /FSCTL_LOCK_VOLUME|FSCTL_DISMOUNT_VOLUME|volume .* is in use|lock volume/i.test(combinedErr);
  if (!lockCheckFailed && !mentionsLock) {
    return null;
  }

  const volumes = Array.isArray(drive?.Volumes) ? drive.Volumes : [];
  const mounts = volumes
    .map((v) => String(v.MountPoint || '').trim())
    .filter(Boolean);
  const targetLabel = mounts.length > 0 ? mounts.join(', ') : 'this drive';

  return {
    title: 'How to clear a volume lock error',
    intro: `Windows or another app currently has an open handle on ${targetLabel}.`,
    steps: [
      `Close any File Explorer windows, command prompts, or apps viewing files on ${targetLabel}.`,
      'Wait a few seconds if Windows Security (antivirus) or Search Indexing just scanned the drive.',
      'Click Re-run Safety Checks below to lock and dismount the volume again.',
    ],
  };
}

export function summarizePasses(res) {
  if (!res) {
    return '';
  }
  if (res.Method === 'native_sanitize') {
    return res.SanitizeDetail || (res.Outcome === 'completed' ? 'Device-native sanitize completed' : 'Device-native sanitize did not complete');
  }
  const passes = Array.isArray(res.Passes) ? res.Passes : [];
  if (passes.length === 0) {
    return `${Math.round(res.ProgressPercent || 0)}%`;
  }
  const isFast = res.Method === 'fast';
  const completedCount = passes.filter((p) => (p.State || '').toLowerCase() === 'completed').length;
  if (res.Outcome === 'completed') {
    return isFast
      ? `${completedCount} of ${passes.length} written and flushed (read-back skipped)`
      : `${completedCount} of ${passes.length} written and verified`;
  }
  const active = passes.find((p) => {
    const s = (p.State || '').toLowerCase();
    return s === 'failed' || s === 'inconclusive' || s === 'writing' || s === 'verifying';
  });
  if (active) {
    return isFast
      ? `Stopped in ${active.Name} (${Math.round(res.ProgressPercent || 0)}% written, read-back skipped)`
      : `${completedCount} pass(es) verified · stopped in ${active.Name} (${Math.round(res.ProgressPercent || 0)}% overall)`;
  }
  return isFast
    ? `${completedCount} of ${passes.length} pass(es) completed (read-back skipped)`
    : `${completedCount} of ${passes.length} pass(es) verified`;
}

export function buildResultFacts(res) {
  const outcome = (res?.Outcome || 'inconclusive').toLowerCase();
  let elapsedSec = -1;
  if (res?.StartedAt && res?.EndedAt) {
    const ms = new Date(res.EndedAt).getTime() - new Date(res.StartedAt).getTime();
    if (Number.isFinite(ms) && ms >= 0) {
      elapsedSec = ms / 1000;
    }
  }
  const endLabel = outcome === 'completed' ? 'Ended' : 'Stopped';
  const endText = elapsedSec >= 0
    ? `${formatIsoTimestamp(res?.EndedAt)} (${formatDuration(elapsedSec)})`
    : formatIsoTimestamp(res?.EndedAt);

  const mismatches = Number(res?.Mismatches || 0);
  const hasFailedLocation = (res?.FailedOffset !== null && res?.FailedOffset !== undefined) ||
    (res?.FailedLBA !== null && res?.FailedLBA !== undefined) ||
    (res?.FailedChunk !== null && res?.FailedChunk !== undefined);

  let mismatchText = formatNumber(mismatches);
  if (mismatches > 0 && res?.FailedOffset !== null && res?.FailedOffset !== undefined) {
    const lbaText = res?.FailedLBA !== null && res?.FailedLBA !== undefined ? `, LBA ${formatNumber(res.FailedLBA)}` : '';
    mismatchText = `${mismatchText}, at offset ${formatNumber(res.FailedOffset)} bytes (${formatBytes(res.FailedOffset, true)}${lbaText})`;
  } else if (mismatches === 0 && outcome === 'inconclusive' && res?.Method !== 'native_sanitize') {
    mismatchText = '0 before interruption';
  }

  const facts = [
    { k: 'Method', v: methodDisplayTitle(res?.Method) },
    { k: 'Started', v: formatIsoTimestamp(res?.StartedAt) },
    { k: endLabel, v: endText },
    { k: res?.Method === 'native_sanitize' ? 'Sanitize detail' : 'Passes', v: summarizePasses(res) },
  ];

  if (res?.Method === 'fast') {
    facts.push({ k: 'Read-back verification', v: 'Skipped (Fast wipe)' });
    if (hasFailedLocation) {
      const loc = [];
      if (res?.FailedOffset !== null && res?.FailedOffset !== undefined) {
        loc.push(`offset ${formatNumber(res.FailedOffset)} bytes (${formatBytes(res.FailedOffset, true)})`);
      }
      if (res?.FailedLBA !== null && res?.FailedLBA !== undefined) {
        loc.push(`LBA ${formatNumber(res.FailedLBA)}`);
      }
      if (res?.FailedChunk !== null && res?.FailedChunk !== undefined) {
        loc.push(`chunk ${formatNumber(res.FailedChunk)}`);
      }
      facts.push({ k: 'Failure location', v: loc.join(', ') });
    }
  } else if (res?.Method !== 'native_sanitize') {
    facts.push({ k: 'Read-back mismatches', v: mismatchText });
    if (mismatches === 0 && hasFailedLocation) {
      const loc = [];
      if (res?.FailedOffset !== null && res?.FailedOffset !== undefined) {
        loc.push(`offset ${formatNumber(res.FailedOffset)} bytes (${formatBytes(res.FailedOffset, true)})`);
      }
      if (res?.FailedLBA !== null && res?.FailedLBA !== undefined) {
        loc.push(`LBA ${formatNumber(res.FailedLBA)}`);
      }
      if (res?.FailedChunk !== null && res?.FailedChunk !== undefined) {
        loc.push(`chunk ${formatNumber(res.FailedChunk)}`);
      }
      facts.push({ k: 'Failure location', v: loc.join(', ') });
    }
  }
  facts.push({ k: 'Errors', v: (res?.ErrMessage || '').trim() || 'None' });

  return {
    outcome,
    endLabel,
    endText,
    facts,
  };
}
