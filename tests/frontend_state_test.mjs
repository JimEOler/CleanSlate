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

test('deriveMethodCards enables level1 and level2 only for eligible HDD and disables native_sanitize', () => {
  const cards = deriveMethodCards(eligibleHDD);
  assert.equal(cards.length, 3);

  const l1 = cards.find((c) => c.id === 'level1');
  const l2 = cards.find((c) => c.id === 'level2');
  const ns = cards.find((c) => c.id === 'native_sanitize');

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
  const l1 = cards.find((c) => c.id === 'level1');
  const l2 = cards.find((c) => c.id === 'level2');
  const ns = cards.find((c) => c.id === 'native_sanitize');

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
    assert.equal(cards.length, 3);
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
