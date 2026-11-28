const EFFECTIVE_OVERWRITE_BPS = 77_500_000;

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

export function estimateOverwriteSeconds(capacityBytes, passes) {
  if (!Number.isFinite(capacityBytes) || capacityBytes <= 0) {
    return 0;
  }
  if (!Number.isFinite(passes) || passes <= 0) {
    return 0;
  }
  return Math.max(1, Math.round((capacityBytes * passes) / EFFECTIVE_OVERWRITE_BPS));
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

export function deriveMethodCards(drive) {
  const media = drive?.Identity?.Media || 'Unknown';
  const eligibility = drive?.Eligibility || 'blocked';
  const capacityBytes = drive?.Identity?.CapacityBytes || 0;
  const blockReasons = Array.isArray(drive?.BlockReasons) ? drive.BlockReasons : [];
  const blockFallback = blockReasons[0] || 'This drive is not eligible for wiping.';

  const overwriteEligible = Boolean(drive) && eligibility === 'eligible_overwrite' && media === 'HDD';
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
    } else if (eligibility === 'protected') {
      sanitizeDisabledReason = blockFallback;
    } else if (drive?.NativeSanitizeNote) {
      sanitizeDisabledReason = drive.NativeSanitizeNote;
    } else {
      sanitizeDisabledReason = blockFallback;
    }
  }

  const l1Seconds = estimateOverwriteSeconds(capacityBytes, 1);
  const l2Seconds = estimateOverwriteSeconds(capacityBytes, 3);

  return [
    {
      id: 'level1',
      title: 'Level 1 · Single-pass overwrite',
      description: 'One pass of 0x00 across the addressable area, with full read-back comparison.',
      passesText: overwriteEligible ? '1 pass' : 'Unavailable',
      etaText: overwriteEligible ? formatApproxDuration(l1Seconds) : '',
      note: '',
      enabled: overwriteEligible,
      disabledReason: overwriteDisabledReason,
    },
    {
      id: 'level2',
      title: 'Level 2 · Legacy three-pass overwrite',
      description: 'Pass 1: 0x00. Pass 2: 0xFF. Pass 3: random data. Each pass is read back and compared. This is a legacy profile. It is not a certification and is not required by current NIST guidance.',
      passesText: overwriteEligible ? '3 passes' : 'Unavailable',
      etaText: overwriteEligible ? formatApproxDuration(l2Seconds) : '',
      note: '',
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
