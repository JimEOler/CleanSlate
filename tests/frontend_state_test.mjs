import test from 'node:test';
import assert from 'node:assert/strict';

import {
  deriveMethodCards,
  defaultMethodForDrive,
  canStartWipe,
  formatBytes,
  formatBinaryBytes,
  formatDuration,
  formatApproxDuration,
  formatThroughput,
  estimateOverwriteSeconds,
  buildConfirmationSummary,
  escapeHtml,
  sameStableIdentity,
  reconcileScanSelection,
  invalidatePreFlight,
  buildResultFacts,
  formatBusMediaShort,
  getRemovableFlashNotice,
  getVolumeLockGuidance,
} from '../frontend/state.js';

const eligibleHDD = {
  DiskNumber: 1,
  DevicePath: '\\\\.\\PHYSICALDRIVE1',
  Identity: {
    Serial: 'WD-WCC7K4XJ2L9P',
    UniqueID: '',
    Model: 'WDC WD40EFRX-68N32N0',
    CapacityBytes: 4000787030016,
    Bus: 'SATA',
    Media: 'HDD',
  },
  LogicalSectorBytes: 512,
  PhysicalSectorBytes: 4096,
  SpindleRPM: 5400,
  IsUSB: false,
  USBBridge: '',
  Volumes: [
    {
      GUID: '\\\\?\\Volume{1111}\\\\',
      MountPoint: 'D:\\',
      Label: 'Archive',
      FileSystem: 'NTFS',
      SizeBytes: 3999688163328,
      Role: '',
      IsForeignOS: false,
    },
  ],
  NativeSanitizeSupported: false,
  NativeSanitizeMethod: '',
  NativeSanitizeNote: 'Device-native sanitize is only supported on positively identified SSD or NVMe drives.',
  Eligibility: 'eligible_overwrite',
  StatusLabel: 'Eligible · overwrite',
  BlockReasons: null,
  ForeignOSPartitions: null,
};

const eligibleNVMe = {
  DiskNumber: 3,
  DevicePath: '\\\\.\\PHYSICALDRIVE3',
  Identity: {
    Serial: '',
    UniqueID: 'NVME-EUI-50026B72',
    Model: 'Crucial CT500P3SSD8',
    CapacityBytes: 500107862016,
    Bus: 'NVMe',
    Media: 'NVMe',
  },
  LogicalSectorBytes: 512,
  PhysicalSectorBytes: 512,
  SpindleRPM: 0,
  IsUSB: false,
  USBBridge: '',
  Volumes: null,
  NativeSanitizeSupported: true,
  NativeSanitizeMethod: 'block_erase',
  NativeSanitizeNote: 'NVMe Block Erase supported (SANICAP bit 1); executed via Windows IOCTL_STORAGE_REINITIALIZE_MEDIA.',
  Eligibility: 'eligible_native_sanitize',
  StatusLabel: 'Eligible · native sanitize',
  BlockReasons: null,
  ForeignOSPartitions: ['Retired Windows OS partition (E:\\)'],
};

const blockedUSB = {
  DiskNumber: 4,
  DevicePath: '\\\\.\\PHYSICALDRIVE4',
  Identity: {
    Serial: '',
    UniqueID: '',
    Model: 'USB Mass Storage Device',
    CapacityBytes: 256060514304,
    Bus: 'USB',
    Media: 'Unknown',
  },
  IsUSB: true,
  USBBridge: '152D:0583',
  Volumes: [
    {
      GUID: '\\\\?\\Volume{2222}\\\\',
      MountPoint: 'F:\\',
      Label: '',
      FileSystem: 'exFAT',
      SizeBytes: 255500000000,
      Role: '',
      IsForeignOS: false,
    },
  ],
  NativeSanitizeSupported: false,
  NativeSanitizeMethod: '',
  NativeSanitizeNote: 'Device-native sanitize is only supported on positively identified SSD or NVMe drives.',
  Eligibility: 'blocked',
  StatusLabel: 'Blocked · unknown media',
  BlockReasons: [
    'Missing serial number and unique ID (cannot safely verify target identity)',
    'Media type is unknown (cannot safely select overwrite or native sanitize)',
  ],
  ForeignOSPartitions: null,
};

function makePassingChecks() {
  return [
    { Name: 'Drives re-enumerated', Detail: 'Enumerated 4 physical drive(s)', Passed: true, Error: '' },
    { Name: 'Target identity matches selection', Detail: 'Matched Disk 1', Passed: true, Error: '' },
    { Name: 'Opened device handle matches target', Detail: 'Verified read-only handle', Passed: true, Error: '' },
    { Name: 'No protected or unresolved volume on target', Detail: 'No protected or unresolved volumes', Passed: true, Error: '' },
    { Name: 'Target volumes locked and dismounted', Detail: 'Locked and dismounted 1 volume(s)', Passed: true, Error: '' },
  ];
}

test('deriveMethodCards enables fast, level1, and level2 only for eligible HDD and disables native_sanitize', () => {
  const cards = deriveMethodCards(eligibleHDD);
  assert.equal(cards.length, 4);

  const fast = cards.find((c) => c.id === 'fast');
  const l1 = cards.find((c) => c.id === 'level1');
  const l2 = cards.find((c) => c.id === 'level2');
  const ns = cards.find((c) => c.id === 'native_sanitize');

  assert.equal(fast.enabled, true);
  assert.equal(fast.passesText, '1 pass (fast)');
  assert.match(fast.description, /skips read-back/i);

  assert.equal(l1.enabled, true);
  assert.equal(l1.passesText, '1 pass');
  assert.match(l1.etaText, /about \d+ h/);

  assert.equal(l2.enabled, true);
  assert.equal(l2.passesText, '3 passes');
  assert.match(l2.etaText, /about \d+ h/);
  assert.match(l2.description, /legacy profile/i);
  assert.match(l2.description, /not a certification/i);

  assert.equal(ns.enabled, false);
  assert.equal(ns.passesText, 'Unavailable');
  assert.match(ns.disabledReason, /magnetic HDD/i);
  assert.equal(defaultMethodForDrive(eligibleHDD), 'level1');
});

test('deriveMethodCards enables native_sanitize only for eligible SSD/NVMe and forbids overwrite', () => {
  const cards = deriveMethodCards(eligibleNVMe);
  const fast = cards.find((c) => c.id === 'fast');
  const l1 = cards.find((c) => c.id === 'level1');
  const l2 = cards.find((c) => c.id === 'level2');
  const ns = cards.find((c) => c.id === 'native_sanitize');

  assert.equal(fast.enabled, false);
  assert.equal(l1.enabled, false);
  assert.equal(l2.enabled, false);
  assert.match(l1.disabledReason, /SSD or NVMe/i);

  assert.equal(ns.enabled, true);
  assert.match(ns.etaText, /NVMe Block Erase/i);
  assert.match(ns.note, /SANICAP bit 1/);
  assert.equal(defaultMethodForDrive(eligibleNVMe), 'native_sanitize');
});

test('deriveMethodCards disables all methods for blocked/protected/null drives', () => {
  for (const d of [blockedUSB, null, undefined]) {
    const cards = deriveMethodCards(d);
    assert.equal(cards.length, 4);
    assert.equal(cards.every((c) => c.enabled === false), true);
    assert.equal(defaultMethodForDrive(d), '');
  }
});

test('canStartWipe requires passed preFlight with all 5 checks passing and explicit confirmation', () => {
  const preFlightOk = {
    passed: true,
    checks: makePassingChecks(),
    drive: eligibleHDD,
  };

  assert.equal(canStartWipe(preFlightOk, true), true);
  assert.equal(canStartWipe(preFlightOk, false), false);
  assert.equal(canStartWipe(null, true), false);
  assert.equal(canStartWipe({ ...preFlightOk, passed: false }, true), false);

  const failedCheck = makePassingChecks();
  failedCheck[4] = { Name: 'Target volumes locked and dismounted', Detail: '', Passed: false, Error: 'in use' };
  assert.equal(canStartWipe({ passed: true, checks: failedCheck, drive: eligibleHDD }, true), false);

  assert.equal(canStartWipe({ passed: true, checks: makePassingChecks().slice(0, 4), drive: eligibleHDD }, true), false);
  assert.equal(canStartWipe({ passed: true, checks: makePassingChecks(), drive: blockedUSB }, true), false);
});

test('formatBytes and formatBinaryBytes format byte sizes accurately', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(-5), '0 B');
  assert.equal(formatBytes(Number.NaN), '0 B');
  assert.equal(formatBytes(512), '512 B');
  assert.equal(formatBytes(4000787030016), '4 TB');
  assert.equal(formatBytes(1640000000000), '1.64 TB');
  assert.equal(formatBytes(256060514304), '256.06 GB');
  assert.equal(formatBytes(1000204886016), '1 TB');

  assert.equal(formatBinaryBytes(0), '0 B');
  assert.equal(formatBinaryBytes(104857600), '100 MiB');
  assert.equal(formatBinaryBytes(3999688163328), '3.64 TiB');
});

test('formatDuration and formatApproxDuration handle seconds cleanly', () => {
  assert.equal(formatDuration(-1), '—');
  assert.equal(formatDuration(Number.NaN), '—');
  assert.equal(formatDuration(0), '0 s');
  assert.equal(formatDuration(42), '42 s');
  assert.equal(formatDuration(125), '2 m 05 s');
  assert.equal(formatDuration(20 * 3600 + 29 * 60), '20 h 29 m');
  assert.equal(formatDuration(14 * 3600 + 31 * 60), '14 h 31 m');

  assert.equal(formatApproxDuration(14 * 3600), 'about 14 h');
  assert.equal(formatApproxDuration(43 * 3600), 'about 43 h');
  assert.equal(formatApproxDuration(900), 'about 15 m');
  assert.equal(formatApproxDuration(20), 'about < 1 m');
});

test('formatThroughput handles B/s through GB/s and invalid inputs', () => {
  assert.equal(formatThroughput(0), '—');
  assert.equal(formatThroughput(-100), '—');
  assert.equal(formatThroughput(Number.NaN), '—');
  assert.equal(formatThroughput(76000000), '76 MB/s');
  assert.equal(formatThroughput(5400000), '5.4 MB/s');
  assert.equal(formatThroughput(1250000000), '1.25 GB/s');
  assert.equal(formatThroughput(512000), '512 KB/s');
});

test('estimateOverwriteSeconds computes realistic HDD overwrite+verify estimates', () => {
  assert.equal(estimateOverwriteSeconds(0, 1), 0);
  assert.equal(estimateOverwriteSeconds(4000787030016, 0), 0);

  const onePass = estimateOverwriteSeconds(4000787030016, 1);
  const threePass = estimateOverwriteSeconds(4000787030016, 3);
  assert.ok(onePass >= 48000 && onePass <= 54000, `expected ~14h (50400s), got ${onePass}`);
  assert.ok(threePass >= 148000 && threePass <= 162000, `expected ~43h (154800s), got ${threePass}`);
});

test('buildConfirmationSummary constructs verbatim confirmation label, affected volumes, foreign OS warning, and StartWipeRequest', () => {
  const hddSummary = buildConfirmationSummary(eligibleHDD, 'level2');
  assert.equal(
    hddSummary.checkboxLabel,
    'I confirm that WDC WD40EFRX-68N32N0, 4 TB, serial WD-WCC7K4XJ2L9P is the drive I intend to erase.'
  );
  assert.deepEqual(hddSummary.affectedVolumes, ['D: Archive']);
  assert.equal(hddSummary.foreignWarningText, '');
  assert.match(hddSummary.warningText, /Level 2 · Legacy three-pass overwrite/);
  assert.match(hddSummary.warningText, /D: Archive/);
  assert.deepEqual(hddSummary.request, {
    diskNumber: 1,
    method: 'level2',
    confirmModel: 'WDC WD40EFRX-68N32N0',
    confirmCapacityBytes: 4000787030016,
    confirmSerialOrUniqueId: 'WD-WCC7K4XJ2L9P',
    confirmed: true,
  });

  const nvmeSummary = buildConfirmationSummary(eligibleNVMe, 'native_sanitize');
  assert.equal(nvmeSummary.request.confirmSerialOrUniqueId, 'NVME-EUI-50026B72');
  assert.deepEqual(nvmeSummary.affectedVolumes, []);
  assert.match(nvmeSummary.warningText, /0 mounted volumes/);
  assert.match(nvmeSummary.foreignWarningText, /Retired Windows OS partition/);
});

test('escapeHtml escapes HTML special characters safely', () => {
  assert.equal(
    escapeHtml('<img src=x onerror="alert(\'xss\')">&'),
    '&lt;img src=x onerror=&quot;alert(&#39;xss&#39;)&quot;&gt;&amp;'
  );
});

test('reconcileScanSelection resets method screen when selected drive disappears, changes identity, or loses eligibility', () => {
  const sameRescan = reconcileScanSelection([eligibleHDD, eligibleNVMe], {
    screen: 'method',
    selectedDiskNumber: 1,
    selectedMethod: 'level1',
    prevDrive: eligibleHDD,
    globalBlockReason: '',
  });
  assert.equal(sameRescan.screen, 'method');
  assert.equal(sameRescan.selectedDiskNumber, 1);
  assert.equal(sameRescan.selectedMethod, 'level1');
  assert.equal(sameRescan.resetFromMethod, false);

  const disappeared = reconcileScanSelection([eligibleNVMe], {
    screen: 'method',
    selectedDiskNumber: 1,
    selectedMethod: 'level1',
    prevDrive: eligibleHDD,
    globalBlockReason: '',
  });
  assert.equal(disappeared.screen, 'target');
  assert.equal(disappeared.selectedMethod, '');
  assert.equal(disappeared.selectedDiskNumber, 3);
  assert.equal(disappeared.resetFromMethod, true);

  const swappedAtSameSlot = {
    ...eligibleHDD,
    Identity: { ...eligibleHDD.Identity, Serial: 'DIFFERENT-SERIAL' },
  };
  const swapped = reconcileScanSelection([swappedAtSameSlot], {
    screen: 'method',
    selectedDiskNumber: 1,
    selectedMethod: 'level1',
    prevDrive: eligibleHDD,
    globalBlockReason: '',
  });
  assert.equal(swapped.screen, 'target');
  assert.equal(swapped.selectedMethod, '');
  assert.equal(swapped.resetFromMethod, true);

  const protectedNow = {
    ...eligibleHDD,
    Eligibility: 'protected',
  };
  const lostEligibility = reconcileScanSelection([protectedNow], {
    screen: 'method',
    selectedDiskNumber: 1,
    selectedMethod: 'level1',
    prevDrive: eligibleHDD,
    globalBlockReason: '',
  });
  assert.equal(lostEligibility.screen, 'target');
  assert.equal(lostEligibility.selectedMethod, '');
  assert.equal(lostEligibility.resetFromMethod, true);
  assert.equal(sameStableIdentity(eligibleHDD, protectedNow), true);
});

test('buildResultFacts separates Failure location when Mismatches === 0 and appends offset when Mismatches > 0', () => {
  const ioErrorZeroMismatch = buildResultFacts({
    Method: 'level1',
    Outcome: 'failed',
    StartedAt: '2026-11-28T04:00:00Z',
    EndedAt: '2026-11-28T04:01:00Z',
    Mismatches: 0,
    FailedOffset: 1048576,
    FailedLBA: 2048,
    FailedChunk: 1,
    ErrMessage: 'WriteFile failed: I/O device error',
    Passes: [{ Index: 1, Name: 'Pass 1', Pattern: '0x00', State: 'failed' }],
  });
  const mismatchRow = ioErrorZeroMismatch.facts.find((f) => f.k === 'Read-back mismatches');
  const failureLocRow = ioErrorZeroMismatch.facts.find((f) => f.k === 'Failure location');
  assert.equal(mismatchRow.v, '0');
  assert.ok(failureLocRow, 'expected separate Failure location row when Mismatches === 0');
  assert.match(failureLocRow.v, /offset 1,048,576 bytes/);
  assert.match(failureLocRow.v, /LBA 2,048/);

  const readBackMismatch = buildResultFacts({
    Method: 'level1',
    Outcome: 'failed',
    StartedAt: '2026-11-28T04:00:00Z',
    EndedAt: '2026-11-28T04:01:00Z',
    Mismatches: 3,
    FailedOffset: 1048576,
    FailedLBA: 2048,
    ErrMessage: 'read-back mismatch',
    Passes: [{ Index: 1, Name: 'Pass 1', Pattern: '0x00', State: 'failed' }],
  });
  const mismatchWithLoc = readBackMismatch.facts.find((f) => f.k === 'Read-back mismatches');
  const noSeparateRow = readBackMismatch.facts.find((f) => f.k === 'Failure location');
  assert.match(mismatchWithLoc.v, /^3, at offset 1,048,576 bytes/);
  assert.match(mismatchWithLoc.v, /LBA 2,048/);
  assert.equal(noSeparateRow, undefined);
});

test('invalidatePreFlight clears stale green checkmarks and sets passed=false', () => {
  const pf = {
    passed: true,
    checks: makePassingChecks(),
    drive: eligibleHDD,
  };
  const invalidated = invalidatePreFlight(pf);
  assert.equal(invalidated.passed, false);
  assert.deepEqual(invalidated.checks, []);
  assert.equal(invalidated.drive, eligibleHDD);
  assert.equal(canStartWipe(invalidated, true), false);
});

const eligibleUSBFlash = {
  DiskNumber: 1,
  DevicePath: '\\\\.\\PHYSICALDRIVE1',
  Identity: {
    Serial: '047902743090',
    UniqueID: 'USBSTOR\\DISK&VEN_&PROD_&REV_PMAP\\0707395F1B7F4924&0:YellowBox',
    Model: 'Generic Physical Disk',
    CapacityBytes: 8011120640,
    Bus: 'USB',
    Media: 'Removable Flash',
  },
  LogicalSectorBytes: 512,
  PhysicalSectorBytes: 512,
  SpindleRPM: 0,
  IsUSB: true,
  IsRemovable: true,
  USBBridge: '',
  Volumes: null,
  NativeSanitizeSupported: false,
  NativeSanitizeMethod: '',
  NativeSanitizeNote: 'Removable USB flash drives do not expose ATA/NVMe firmware sanitize. Host overwrite is available, though wear-leveled/spare flash blocks outside host-visible LBAs cannot be independently verified.',
  Eligibility: 'eligible_overwrite',
  StatusLabel: 'Eligible · overwrite (USB flash)',
  BlockReasons: null,
  ForeignOSPartitions: null,
};

test('deriveMethodCards enables fast, level1, and level2 for Removable Flash with wear-leveling notice and disables native_sanitize', () => {
  const cards = deriveMethodCards(eligibleUSBFlash);
  assert.equal(cards.length, 4);

  const fast = cards.find((c) => c.id === 'fast');
  const l1 = cards.find((c) => c.id === 'level1');
  const l2 = cards.find((c) => c.id === 'level2');
  const ns = cards.find((c) => c.id === 'native_sanitize');

  assert.equal(fast.enabled, true);
  assert.equal(fast.passesText, '1 pass (fast)');
  assert.match(fast.etaText, /about \d+ m/);
  assert.match(fast.note, /wear-leveled/i);

  assert.equal(l1.enabled, true);
  assert.equal(l1.passesText, '1 pass');
  assert.match(l1.etaText, /about \d+ m/);
  assert.match(l1.note, /wear-leveled/i);

  assert.equal(l2.enabled, true);
  assert.equal(l2.passesText, '3 passes');
  assert.match(l2.note, /wear-leveled/i);

  assert.equal(ns.enabled, false);
  assert.equal(ns.passesText, 'Unavailable');
  assert.equal(ns.disabledReason, 'Not available for removable USB flash drives. Use an overwrite level.');
  assert.equal(defaultMethodForDrive(eligibleUSBFlash), 'level1');
  assert.equal(formatBusMediaShort(eligibleUSBFlash), 'Removable Flash · USB');
});

test('getRemovableFlashNotice and buildConfirmationSummary surface flash wear-leveling warning', () => {
  const notice = getRemovableFlashNotice(eligibleUSBFlash);
  assert.ok(notice, 'expected non-null notice for Removable Flash');
  assert.match(notice.title, /flash/i);
  assert.match(notice.body, /wear-leveled/i);
  assert.match(notice.body, /spare blocks/i);

  assert.equal(getRemovableFlashNotice(eligibleHDD), null);
  assert.equal(getRemovableFlashNotice(null), null);

  const summary = buildConfirmationSummary(eligibleUSBFlash, 'level1');
  assert.match(summary.flashWarningText, /wear-leveled/i);
  assert.match(summary.flashWarningText, /spare blocks/i);
  assert.equal(summary.request.method, 'level1');
  assert.equal(summary.request.confirmSerialOrUniqueId, '047902743090');
});

test('getVolumeLockGuidance returns actionable steps on FSCTL_LOCK_VOLUME failures and null otherwise', () => {
  const driveWithD = { ...eligibleUSBFlash, Volumes: [{ MountPoint: 'D:\\' }] };
  const failedLockPF = {
    passed: false,
    checks: [
      { Name: 'Drives re-enumerated', Passed: true },
      { Name: 'Target volumes locked and dismounted', Passed: false, Error: 'FSCTL_LOCK_VOLUME: Access is denied' },
    ],
  };
  const g = getVolumeLockGuidance(failedLockPF, '', '', driveWithD);
  assert.ok(g, 'expected guidance when lock check fails');
  assert.match(g.intro, /D:\\/);
  assert.equal(g.steps.length, 3);
  assert.match(g.steps[0], /File Explorer/i);

  assert.equal(getVolumeLockGuidance({ passed: true, checks: makePassingChecks() }, '', '', driveWithD), null);
});

test('buildResultFacts shows skipped read-back for Fast wipe instead of 0 mismatches', () => {
  const fastResult = buildResultFacts({
    Method: 'fast',
    Outcome: 'completed',
    StartedAt: '2026-11-28T18:00:00Z',
    EndedAt: '2026-11-28T18:00:45Z',
    Mismatches: 0,
    ProgressPercent: 100,
    Passes: [{ Index: 1, Name: 'Pass 1', Pattern: '0x00', State: 'completed', BytesWritten: 8011120640, BytesVerified: 0 }],
  });
  const verifyRow = fastResult.facts.find((f) => f.k === 'Read-back verification');
  const mismatchRow = fastResult.facts.find((f) => f.k === 'Read-back mismatches');
  assert.equal(verifyRow?.v, 'Skipped (Fast wipe)');
  assert.equal(mismatchRow, undefined);
});
