'use strict';

import { Clipboard, Events } from '@wailsio/runtime';
import * as desktopService from '../bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js';

const APP_METHODS = Object.freeze({
  getRuntimeStatus: desktopService.GetRuntimeStatus,
  getApplicationUpdateStatus: desktopService.GetApplicationUpdateStatus,
  newSession: desktopService.NewSession,
  openSession: desktopService.OpenSession,
  loadReferencedPlayerConfig: desktopService.LoadReferencedPlayerConfig,
  newPlayerConfig: desktopService.NewPlayerConfig,
  openPlayerConfig: desktopService.OpenPlayerConfig,
  requestTerminalActivation: desktopService.RequestTerminalActivation,
  requestTerminalClear: desktopService.RequestTerminalClear,
  resolveTerminalSwitch: desktopService.ResolveTerminalSwitch,
  resolveCommandExecution: desktopService.ResolveCommandExecution,
  resolveTerminalNavigation: desktopService.ResolveTerminalNavigation,
  forceHackSuccess: desktopService.ForceHackSuccess,
  resetFailedHack: desktopService.ResetFailedHack,
  resetCommandState: desktopService.ResetCommandState,
  resolveApplicationUpdateOffer: desktopService.ResolveApplicationUpdateOffer,
  resolveApplicationUpdateRestart: desktopService.ResolveApplicationUpdateRestart,
  replaceTerminalGroups: desktopService.ReplaceTerminalGroups,
  inspectFacilityDependencies: desktopService.InspectFacilityDependencies,
  previewFacility: desktopService.PreviewFacility,
  saveAuthoring: desktopService.SaveAuthoring,
  resetScene: desktopService.ResetScene,
  describePresentation: desktopService.DescribePresentation,
  resetFacilityDevice: desktopService.ResetFacilityDevice,
  applyFacilityDeviceTransition: desktopService.ApplyFacilityDeviceTransition,
  forceFacilityDeviceState: desktopService.ForceFacilityDeviceState,
  setFacilityConditionActive: desktopService.SetFacilityConditionActive,
  addCharacter: desktopService.AddCharacter,
  updateCharacter: desktopService.UpdateCharacter,
  deleteCharacter: desktopService.DeleteCharacter,
  renameLogicalSession: desktopService.RenameLogicalSession,
  assignCharacter: desktopService.AssignCharacter,
  releaseCharacter: desktopService.ReleaseCharacter,
  moveCharacter: desktopService.MoveCharacter,
  setActiveController: desktopService.SetActiveController,
  startBroadcast: desktopService.StartBroadcast,
  endBroadcast: desktopService.EndBroadcast,
  openUrl: desktopService.OpenURL,
  openLogLocation: desktopService.OpenLogLocation,
  getPublicAccess: desktopService.GetPublicAccess,
  copyPublicAccessCredentials: desktopService.CopyPublicAccessCredentials,
  savePublicAccessSettings: desktopService.SavePublicAccessSettings,
  generatePlayerPassword: desktopService.GeneratePlayerPassword,
  startPublicAccess: desktopService.StartPublicAccess,
  stopPublicAccess: desktopService.StopPublicAccess,
  getAgentAccess: desktopService.GetAgentAccess,
  enableAgentAccess: desktopService.EnableAgentAccess,
  disableAgentAccess: desktopService.DisableAgentAccess,
  replaceAgentAccessKey: desktopService.ReplaceAgentAccessKey,
  decideAgentConfirmation: desktopService.DecideAgentConfirmation,
  checkSession: desktopService.CheckSession,
});

const DISPOSE = Symbol.for('fallout-terminal.desktop-api.dispose');
const subscriptions = new Set();
const eventSubscriptions = new Map();
const requiredEvents = Object.freeze([
  ['server-info', 'serverInfo'],
  ['client-count', 'clientCount'],
  ['hack-state', 'hackState'],
  ['coordination-state', 'coordinationState'],
]);

function invoke(binding, ...args) {
  try {
    if (typeof binding !== 'function') throw new Error('Wails desktop binding is unavailable');
    return Promise.resolve(binding(...args));
  } catch (error) {
    return Promise.reject(error);
  }
}

function command(binding, ...args) {
  return invoke(binding, ...args).catch((error) => ({
    ok: false,
    error: error instanceof Error ? error.message : String(error),
  }));
}

function snapshotPortableSession(session) {
  if (typeof globalThis.structuredClone === 'function') return globalThis.structuredClone(session);
  return JSON.parse(JSON.stringify(session));
}

function normalizeTerminalGroups(groups) {
  if (!Array.isArray(groups)) return [];
  return groups.map((group) => {
    const value = group && typeof group === 'object' ? group : {};
    return {
      id: typeof value.id === 'string' ? value.id : '',
      name: typeof value.name === 'string' ? value.name : '',
      terminalIds: Array.isArray(value.terminalIds)
        ? value.terminalIds.filter(terminalId => typeof terminalId === 'string')
        : [],
    };
  });
}


function normalizePortableSession(session) {
  if (!session || typeof session !== 'object') return null;
  return { ...snapshotPortableSession(session), terminalGroups: normalizeTerminalGroups(session.terminalGroups) };
}

function normalizeSessionResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  return Object.freeze({ ...value, session: normalizePortableSession(value.session) });
}

// trackRuntimeListener registers and returns the unsubscribe of a runtime
// listener whose deliveries check listener.active: the first call clears it
// and releases the runtime listener.
function trackRuntimeListener(listener, releaseRuntime) {
  const unsubscribe = () => {
    if (!listener.active) return;
    listener.active = false;
    subscriptions.delete(unsubscribe);
    releaseRuntime();
  };
  subscriptions.add(unsubscribe);
  return unsubscribe;
}

async function writeClipboardText(value) {
  if (typeof value !== 'string' || value === '') return false;
  try {
    if (typeof Clipboard?.SetText !== 'function') return false;
    await Clipboard.SetText(value);
    return true;
  } catch {
    return false;
  }
}

const TERMINAL_SWITCH_STATUSES = new Set(['activated', 'cleared', 'decision-required', 'cancelled']);

function normalizeSwitchCommandResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  const status = typeof value.status === 'string' && TERMINAL_SWITCH_STATUSES.has(value.status)
    ? value.status
    : '';
  const switchId = typeof value.switchId === 'string' ? value.switchId : '';
  const state = value.state && typeof value.state === 'object' ? value.state : null;
  let error = typeof value.error === 'string' ? value.error : '';
  if (!ok && !error) error = 'Terminal switch command failed';
  return Object.freeze({ ok, error, status, switchId, state });
}

function switchCommand(binding, ...args) {
  return command(binding, ...args).then(normalizeSwitchCommandResult);
}

function normalizeCommandExecutionResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  const state = value.state && typeof value.state === 'object' ? value.state : null;
  const facilityResult = value.facilityResult && typeof value.facilityResult === 'object'
    ? normalizeFacilityOperationResult(value.facilityResult)
    : null;
  const error = ok ? '' : 'СОСТОЯНИЕ КОМАНДЫ НЕ УДАЛОСЬ СОХРАНИТЬ';
  return Object.freeze({ ok, error, state, facilityResult });
}

function normalizeTerminalNavigationResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  const state = value.state && typeof value.state === 'object' ? value.state : null;
  const error = ok ? '' : (typeof value.error === 'string' && value.error
    ? value.error
    : 'ПЕРЕХОД БОЛЬШЕ НЕ ДЕЙСТВИТЕЛЕН');
  return Object.freeze({ ok, error, state });
}

function normalizePlayerConfigResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  const canceled = value.canceled === true;
  const config = value.playerConfig && typeof value.playerConfig === 'object' ? value.playerConfig : null;
  const session = normalizePortableSession(value.session);
  const state = value.state && typeof value.state === 'object' ? value.state : null;
  let error = typeof value.error === 'string' ? value.error : '';
  if (!ok && !canceled && !error) error = 'Player config command failed';
  return Object.freeze({ ok, canceled, error, config, session, state });
}

function playerConfigCommand(binding, ...args) {
  return command(binding, ...args).then(normalizePlayerConfigResult);
}

function normalizeSessionStateResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  const revision = Number.isSafeInteger(value.revision) ? value.revision : 0;
  const session = normalizePortableSession(value.session);
  let error = typeof value.error === 'string' ? value.error : '';
  if (!ok && !error) error = 'Command state mutation failed';
  return Object.freeze({ ok, error, revision, session });
}

function sessionStateCommand(binding, payload) {
  return command(binding, payload).then(normalizeSessionStateResult);
}

function normalizeTerminalGroupReplacementPayload(payload) {
  const source = payload && typeof payload === 'object' ? payload : {};
  return {
    terminalGroups: normalizeTerminalGroups(source.terminalGroups),
    expectedSessionRevision: Number.isSafeInteger(source.expectedSessionRevision)
      && source.expectedSessionRevision >= 0 ? source.expectedSessionRevision : 0,
    expectedCoordinationRevision: Number.isSafeInteger(source.expectedCoordinationRevision)
      && source.expectedCoordinationRevision >= 0 ? source.expectedCoordinationRevision : 0,
  };
}

function normalizeTerminalGroupReplacementResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  let error = typeof value.error === 'string' ? value.error : '';
  if (ok) error = '';
  if (!ok && !error) error = 'Terminal group replacement failed';
  return Object.freeze({
    ok,
    error,
    sessionRevision: Number.isSafeInteger(value.sessionRevision) && value.sessionRevision >= 0
      ? value.sessionRevision
      : 0,
    authoringRevision: nonnegativeSafeInteger(value.authoringRevision),
    session: normalizePortableSession(value.session),
    coordinationState: value.coordinationState && typeof value.coordinationState === 'object'
      ? snapshotPortableSession(value.coordinationState)
      : null,
  });
}

function replaceTerminalGroupsCommand(payload) {
  try {
    const request = normalizeTerminalGroupReplacementPayload(payload);
    return command(APP_METHODS.replaceTerminalGroups, request)
      .then(normalizeTerminalGroupReplacementResult);
  } catch (error) {
    return Promise.resolve(normalizeTerminalGroupReplacementResult({
      error: error instanceof Error ? error.message : String(error),
    }));
  }
}

const FACILITY_FAILURES = new Set([
  'unspecified',
  'rejected',
  'missing-reference',
  'invalid-transition',
  'precondition-failed',
  'stale-revision',
  'conflict',
  'duplicate',
  'invalid-configuration',
  'persistence-failed',
  'runtime-context-ended',
]);
const FACILITY_ENTITY_KINDS = new Set([
  'unspecified',
  'device',
  'device-state',
  'device-transition',
  'condition',
  'recovery-program',
]);
const FACILITY_DEPENDENCY_KINDS = new Set([
  'unspecified',
  'transition-precondition',
  'transition-condition-effect',
  'recovery-reference',
  'recovery-program-transition',
  'command-action',
  'name-variant',
  'entry-content-variant',
  'visibility',
  'availability',
  'diagnostic-scope',
  'diagnostic-effect',
]);

function facilityFailure(value, ok = false) {
  if (ok) return '';
  return typeof value === 'string' && FACILITY_FAILURES.has(value) ? value : 'unspecified';
}

function normalizeFacilityIssue(issue) {
  const value = issue && typeof issue === 'object' ? issue : {};
  const result = {
    code: facilityFailure(value.code),
    entityKind: typeof value.entityKind === 'string' ? value.entityKind : '',
  };
  if (Object.hasOwn(value, 'entityId') && typeof value.entityId === 'string') {
    result.entityId = value.entityId;
  }
  if (Object.hasOwn(value, 'referenceKind') && typeof value.referenceKind === 'string') {
    result.referenceKind = value.referenceKind;
  }
  if (Object.hasOwn(value, 'referenceId') && typeof value.referenceId === 'string') {
    result.referenceId = value.referenceId;
  }
  return Object.freeze(result);
}

function normalizeFacilityEntityReference(reference) {
  if (!reference || typeof reference !== 'object') return null;
  const rawKind = typeof reference.kind === 'string' ? reference.kind : '';
  const result = {
    kind: FACILITY_ENTITY_KINDS.has(rawKind) ? rawKind : 'unspecified',
    entityId: typeof reference.entityId === 'string' ? reference.entityId : '',
  };
  if (Object.hasOwn(reference, 'ownerId') && typeof reference.ownerId === 'string') {
    result.ownerId = reference.ownerId;
  }
  return Object.freeze(result);
}

function normalizeFacilityDependency(dependency) {
  const value = dependency && typeof dependency === 'object' ? dependency : {};
  const rawKind = typeof value.kind === 'string' ? value.kind : '';
  const result = {
    kind: FACILITY_DEPENDENCY_KINDS.has(rawKind) ? rawKind : 'unspecified',
    sourceId: typeof value.sourceId === 'string' ? value.sourceId : '',
    targetId: typeof value.targetId === 'string' ? value.targetId : '',
    property: typeof value.property === 'string' ? value.property : '',
  };
  if (Object.hasOwn(value, 'terminalId') && typeof value.terminalId === 'string') {
    result.terminalId = value.terminalId;
  }
  return Object.freeze(result);
}

function normalizeFacilityDependencyReport(report) {
  if (!report || typeof report !== 'object') return null;
  return Object.freeze({
    target: normalizeFacilityEntityReference(report.target),
    dependencies: Object.freeze(Array.isArray(report.dependencies)
      ? report.dependencies.map(normalizeFacilityDependency)
      : []),
  });
}

function facilityIDs(values) {
  return Object.freeze(Array.isArray(values) ? values.filter(value => typeof value === 'string') : []);
}

function normalizeFacilityOperationResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  return Object.freeze({
    ok,
    changed: value.changed === true,
    correlationId: typeof value.correlationId === 'string' ? value.correlationId : '',
    failure: facilityFailure(value.failure, ok),
    issues: Object.freeze(Array.isArray(value.issues) ? value.issues.map(normalizeFacilityIssue) : []),
    sessionRevision: nonnegativeSafeInteger(value.sessionRevision),
    previousFacilityRevision: nonnegativeSafeInteger(value.previousFacilityRevision),
    resultingFacilityRevision: nonnegativeSafeInteger(value.resultingFacilityRevision),
    affectedDeviceIds: facilityIDs(value.affectedDeviceIds),
    affectedConditionIds: facilityIDs(value.affectedConditionIds),
    authoringRevision: nonnegativeSafeInteger(value.authoringRevision),
    resetCommands: Object.freeze(Array.isArray(value.resetCommands)
      ? value.resetCommands.map(reference => Object.freeze({
        terminalId: typeof reference?.terminalId === 'string' ? reference.terminalId : '',
        commandId: typeof reference?.commandId === 'string' ? reference.commandId : '',
      }))
      : []),
    session: normalizePortableSession(value.session),
  });
}


function normalizeFacilityDependencyInspectionPayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    target: normalizeFacilityEntityReference(value.target),
    expectedSessionRevision: nonnegativeSafeInteger(value.expectedSessionRevision),
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
  };
}

function normalizeFacilityDependencyInspectionResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  return Object.freeze({
    ok,
    failure: facilityFailure(value.failure, ok),
    issues: Object.freeze(Array.isArray(value.issues) ? value.issues.map(normalizeFacilityIssue) : []),
    sessionRevision: nonnegativeSafeInteger(value.sessionRevision),
    facilityRevision: nonnegativeSafeInteger(value.facilityRevision),
    report: normalizeFacilityDependencyReport(value.report),
  });
}

function sameFacilityEntityReference(left, right) {
  if (left === null || right === null) return left === right;
  return left.kind === right.kind
    && left.entityId === right.entityId
    && Object.hasOwn(left, 'ownerId') === Object.hasOwn(right, 'ownerId')
    && left.ownerId === right.ownerId;
}

function facilityInspectionConflict(request) {
  return normalizeFacilityDependencyInspectionResult({
    ok: false,
    failure: 'conflict',
    issues: [{ code: 'conflict', entityKind: 'desktop-result' }],
    sessionRevision: request.expectedSessionRevision,
    facilityRevision: request.expectedFacilityRevision,
  });
}

function validateFacilityDependencyInspectionResult(result, request) {
  if (!result.ok) return result;
  const consistent = result.sessionRevision === request.expectedSessionRevision
    && result.facilityRevision === request.expectedFacilityRevision
    && result.report !== null
    && sameFacilityEntityReference(result.report.target, request.target);
  return consistent ? result : facilityInspectionConflict(request);
}

function normalizeFacilityPreviewPayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  const result = {
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    expectedAuthoringRevision: nonnegativeSafeInteger(value.expectedAuthoringRevision),
    terminalId: typeof value.terminalId === 'string' ? value.terminalId : '',
  };
  if (value.deviceState && typeof value.deviceState === 'object') {
    result.deviceState = {
      DeviceID: typeof value.deviceState.deviceId === 'string' ? value.deviceState.deviceId : '',
      StateID: typeof value.deviceState.stateId === 'string' ? value.deviceState.stateId : '',
    };
  }
  if (value.condition && typeof value.condition === 'object') {
    result.condition = {
      ConditionID: typeof value.condition.conditionId === 'string' ? value.condition.conditionId : '',
      Active: value.condition.active === true,
    };
  }
  return result;
}

function normalizeFacilityPreviewResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  return Object.freeze({
    ok,
    failure: facilityFailure(value.failure, ok),
    issues: Object.freeze(Array.isArray(value.issues) ? value.issues.map(normalizeFacilityIssue) : []),
    facilityRevision: nonnegativeSafeInteger(value.facilityRevision),
    terminal: value.terminal && typeof value.terminal === 'object'
      ? snapshotPortableSession(value.terminal)
      : null,
    current: value.current && typeof value.current === 'object'
      ? snapshotPortableSession(value.current)
      : null,
    differences: Object.freeze(Array.isArray(value.differences)
      ? value.differences.map(difference => Object.freeze(snapshotPortableSession(difference)))
      : []),
  });
}

function facilityPreviewConflict(request) {
  return normalizeFacilityPreviewResult({
    ok: false,
    failure: 'conflict',
    issues: [{ code: 'conflict', entityKind: 'desktop-result' }],
    facilityRevision: request.expectedFacilityRevision,
  });
}

function validateFacilityPreviewResult(result, request) {
  if (!result.ok) return result;
  const consistent = result.facilityRevision === request.expectedFacilityRevision
    && result.terminal !== null
    && result.terminal.terminalId === request.terminalId;
  return consistent ? result : facilityPreviewConflict(request);
}

function normalizeFacilityDeviceResetPayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    deviceId: typeof value.deviceId === 'string' ? value.deviceId : '',
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    correlationId: typeof value.correlationId === 'string' ? value.correlationId : '',
  };
}

function normalizeFacilityDeviceTransitionPayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    deviceId: optionalString(value.deviceId),
    transitionId: optionalString(value.transitionId),
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    correlationId: optionalString(value.correlationId),
  };
}

function normalizeFacilityDeviceForcePayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    deviceId: optionalString(value.deviceId),
    stateId: optionalString(value.stateId),
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    correlationId: optionalString(value.correlationId),
  };
}

function normalizeFacilityConditionActivePayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    conditionId: optionalString(value.conditionId),
    active: value.active === true,
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    correlationId: optionalString(value.correlationId),
  };
}

const FACILITY_CAPABILITIES = new Set([
  'execute-command', 'view-entry', 'hack', 'terminal-transition', 'run-recovery-program',
]);

const FACILITY_CHANGE_REFUSAL_REASONS = new Set([
  'declined', 'precondition-failed', 'transition-unavailable', 'fault-blocked', 'stale', 'withdrawn', 'failed',
  'unspecified',
]);

// Each feed variant key with its normalized kind and author. An
// Overseer-side change made by Claude through the agent endpoint carries
// actor "agent" and reads as Claude's (043 FR-058).
const FACILITY_CHANGE_VARIANTS = [
  ['transition', 'transition', 'overseer'],
  ['forced', 'forced', 'overseer'],
  ['fault', 'fault', 'overseer'],
  ['reset', 'reset', 'overseer'],
  ['sceneReset', 'scene-reset', 'overseer'],
  ['playerCommand', 'player-command', 'terminal'],
  ['playerRefusal', 'player-refusal', 'terminal'],
];

// normalizeFacilityChange returns one frozen feed entry, or null for an entry
// without exactly one variant, a device, and safe-integer sequence and time.
function normalizeFacilityChange(change) {
  if (!change || typeof change !== 'object') return null;
  const present = FACILITY_CHANGE_VARIANTS.filter(([key]) => change[key] && typeof change[key] === 'object');
  if (present.length !== 1
    || typeof change.deviceId !== 'string' || change.deviceId === ''
    || !Number.isSafeInteger(change.sequence)
    || !Number.isSafeInteger(change.occurredAtUnixMs)) {
    return null;
  }
  const [[key, kind, variantAuthor]] = present;
  const author = variantAuthor === 'overseer' && change.actor === 'agent' ? 'agent' : variantAuthor;
  const variant = change[key];
  let reason = '';
  if (kind === 'player-refusal') {
    reason = FACILITY_CHANGE_REFUSAL_REASONS.has(variant.reason) ? variant.reason : 'unspecified';
  }
  return Object.freeze({
    sequence: change.sequence,
    deviceId: change.deviceId,
    occurredAtUnixMs: change.occurredAtUnixMs,
    kind,
    author,
    transitionId: optionalString(variant.transitionId),
    fromStateId: optionalString(variant.fromStateId),
    toStateId: optionalString(variant.toStateId),
    conditionId: optionalString(variant.conditionId),
    active: variant.active === true,
    conditionIds: facilityIDs(variant.conditionIds),
    terminalId: optionalString(variant.terminalId),
    commandId: optionalString(variant.commandId),
    reason,
    entryId: optionalString(variant.entryId),
    capability: FACILITY_CAPABILITIES.has(variant.capability) ? variant.capability : '',
    // A refusal stands for at least one attempt; repeats raise the count.
    attempts: Number.isSafeInteger(variant.attempts) && variant.attempts > 1 ? variant.attempts : 1,
  });
}

// normalizeCoordinationState normalizes the device feed and leaves a state
// without one untouched.
function normalizeCoordinationState(payload) {
  if (!payload || typeof payload !== 'object' || !Object.hasOwn(payload, 'facilityChanges')) return payload;
  const changes = Array.isArray(payload.facilityChanges)
    ? payload.facilityChanges.map(normalizeFacilityChange).filter(Boolean)
    : [];
  return { ...payload, facilityChanges: Object.freeze(changes) };
}

function facilityOperationConflict(request) {
  return normalizeFacilityOperationResult({
    ok: false,
    changed: false,
    correlationId: request.correlationId,
    failure: 'conflict',
    issues: [{ code: 'conflict', entityKind: 'desktop-result' }],
    previousFacilityRevision: request.expectedFacilityRevision,
    resultingFacilityRevision: request.expectedFacilityRevision,
  });
}

function facilityIDsAreUnique(values) {
  return values.every(value => value !== '') && new Set(values).size === values.length;
}

function validateFacilityMutationResult(result, request, operation) {
  if (!result.ok) {
    // Only a stale rejection carries the canonical session, at its revision.
    if (result.session === null) return result;
    const staleWithSession = result.failure === 'stale-revision'
      && Number(result.session.facility?.revision) === result.resultingFacilityRevision;
    return staleWithSession ? result : facilityOperationConflict(request);
  }
  const canonicalFacilityRevision = Number(result.session?.facility?.revision);
  const expectedResultingRevision = request.expectedFacilityRevision + (result.changed ? 1 : 0);
  let affectedIDsAreValid = facilityIDsAreUnique(result.affectedDeviceIds)
    && facilityIDsAreUnique(result.affectedConditionIds);
  if (!result.changed) {
    affectedIDsAreValid = affectedIDsAreValid
      && result.affectedDeviceIds.length === 0
      && result.affectedConditionIds.length === 0;
  } else if (operation === 'device-reset') {
    // A reset may restore only the device's own faults.
    const conditions = Array.isArray(result.session?.facility?.conditions) ? result.session.facility.conditions : [];
    affectedIDsAreValid = affectedIDsAreValid
      && (result.affectedDeviceIds.length === 0
        || (result.affectedDeviceIds.length === 1 && result.affectedDeviceIds[0] === request.deviceId))
      && result.affectedDeviceIds.length + result.affectedConditionIds.length > 0
      && result.affectedConditionIds.every(id => conditions.some(
        condition => condition?.id === id && condition?.device?.deviceId === request.deviceId));
  } else if (operation === 'device-transition') {
    affectedIDsAreValid = affectedIDsAreValid
      && result.affectedDeviceIds.length === 1
      && result.affectedDeviceIds[0] === request.deviceId;
  } else if (operation === 'device-force') {
    affectedIDsAreValid = affectedIDsAreValid
      && result.affectedDeviceIds.length === 1
      && result.affectedDeviceIds[0] === request.deviceId
      && result.affectedConditionIds.length === 0;
  } else if (operation === 'condition-active') {
    affectedIDsAreValid = affectedIDsAreValid
      && result.affectedDeviceIds.length === 0
      && result.affectedConditionIds.length === 1
      && result.affectedConditionIds[0] === request.conditionId;
  }
  // An authored transition never loops to its source state, so it always changes the device.
  if (operation === 'device-transition' && !result.changed) affectedIDsAreValid = false;
  const consistent = result.correlationId === request.correlationId
    && result.previousFacilityRevision === request.expectedFacilityRevision
    && result.resultingFacilityRevision === expectedResultingRevision
    && affectedIDsAreValid
    && (result.session === null || (Number.isSafeInteger(canonicalFacilityRevision)
      && canonicalFacilityRevision === result.resultingFacilityRevision))
    && (!result.changed || (result.session !== null
      && result.sessionRevision > 0
      && Number.isSafeInteger(canonicalFacilityRevision)));
  return consistent ? result : facilityOperationConflict(request);
}

function facilityBindingFailure(normalize) {
  return normalize({
    ok: false,
    failure: 'runtime-context-ended',
    issues: [{ code: 'runtime-context-ended', entityKind: 'desktop-binding' }],
  });
}



function inspectFacilityDependenciesCommand(payload) {
  try {
    const request = normalizeFacilityDependencyInspectionPayload(payload);
    return invoke(APP_METHODS.inspectFacilityDependencies, request)
      .then(normalizeFacilityDependencyInspectionResult)
      .then(result => validateFacilityDependencyInspectionResult(result, request))
      .catch(() => facilityBindingFailure(normalizeFacilityDependencyInspectionResult));
  } catch {
    return Promise.resolve(facilityBindingFailure(normalizeFacilityDependencyInspectionResult));
  }
}

function previewFacilityCommand(payload) {
  try {
    const request = normalizeFacilityPreviewPayload(payload);
    return invoke(APP_METHODS.previewFacility, request)
      .then(normalizeFacilityPreviewResult)
      .then(result => validateFacilityPreviewResult(result, request))
      .catch(() => facilityBindingFailure(normalizeFacilityPreviewResult));
  } catch {
    return Promise.resolve(facilityBindingFailure(normalizeFacilityPreviewResult));
  }
}

function facilityMutationCommand(binding, payload, normalizePayload, operation) {
  try {
    const request = normalizePayload(payload);
    return invoke(binding, request)
      .then(normalizeFacilityOperationResult)
      .then(result => validateFacilityMutationResult(result, request, operation))
      .catch(() => facilityBindingFailure(normalizeFacilityOperationResult));
  } catch {
    return Promise.resolve(facilityBindingFailure(normalizeFacilityOperationResult));
  }
}

function normalizeAuthoringSavePayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    // Capture the complete portable document now so later UI or event
    // mutations cannot change which edit the backend validates.
    session: value.session && typeof value.session === 'object'
      ? snapshotPortableSession(value.session)
      : null,
    expectedAuthoringRevision: nonnegativeSafeInteger(value.expectedAuthoringRevision),
    correlationId: typeof value.correlationId === 'string' ? value.correlationId : '',
  };
}

function authoringResultConflict(request) {
  return normalizeFacilityOperationResult({
    ok: false,
    changed: false,
    correlationId: request.correlationId,
    failure: 'conflict',
    issues: [{ code: 'conflict', entityKind: 'desktop-result' }],
    authoringRevision: request.expectedAuthoringRevision,
  });
}

// validateAuthoringSaveResult accepts a save only when it belongs to the
// request and its authoring revision advanced exactly when it changed.
function validateAuthoringSaveResult(result, request) {
  if (result.correlationId !== request.correlationId) return authoringResultConflict(request);
  if (!result.ok) return result;
  const wantAuthoringRevision = request.expectedAuthoringRevision + (result.changed ? 1 : 0);
  const consistent = result.session !== null
    && result.authoringRevision === wantAuthoringRevision
    && (!result.changed || result.sessionRevision > 0);
  return consistent ? result : authoringResultConflict(request);
}

function saveAuthoringCommand(payload) {
  try {
    const request = normalizeAuthoringSavePayload(payload);
    return invoke(APP_METHODS.saveAuthoring, request)
      .then(normalizeFacilityOperationResult)
      .then(result => validateAuthoringSaveResult(result, request))
      .catch(() => facilityBindingFailure(normalizeFacilityOperationResult));
  } catch {
    return Promise.resolve(facilityBindingFailure(normalizeFacilityOperationResult));
  }
}

function normalizeSceneResetPayload(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  return {
    expectedSessionRevision: nonnegativeSafeInteger(value.expectedSessionRevision),
    expectedFacilityRevision: nonnegativeSafeInteger(value.expectedFacilityRevision),
    correlationId: typeof value.correlationId === 'string' ? value.correlationId : '',
  };
}

// validateSceneResetResult accepts a reset that started from the counted
// facility revision and returned the starting scene when it changed.
function validateSceneResetResult(result, request) {
  if (result.correlationId !== request.correlationId) return facilityOperationConflict(request);
  if (!result.ok) return result;
  const consistent = result.previousFacilityRevision === request.expectedFacilityRevision
    && result.session !== null
    && (!result.changed || result.sessionRevision > request.expectedSessionRevision);
  return consistent ? result : facilityOperationConflict(request);
}

function resetSceneCommand(payload) {
  try {
    const request = normalizeSceneResetPayload(payload);
    return invoke(APP_METHODS.resetScene, request)
      .then(normalizeFacilityOperationResult)
      .then(result => validateSceneResetResult(result, request))
      .catch(() => facilityBindingFailure(normalizeFacilityOperationResult));
  } catch {
    return Promise.resolve(facilityBindingFailure(normalizeFacilityOperationResult));
  }
}

function normalizePresentationResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  return Object.freeze({
    ok,
    failure: facilityFailure(value.failure, ok),
    sessionRevision: nonnegativeSafeInteger(value.sessionRevision),
    facilityRevision: nonnegativeSafeInteger(value.facilityRevision),
    authoringRevision: nonnegativeSafeInteger(value.authoringRevision),
    terminals: Object.freeze(Array.isArray(value.terminals)
      ? value.terminals.map(terminal => Object.freeze(snapshotPortableSession(terminal)))
      : []),
  });
}

function describePresentationCommand(payload) {
  const request = {
    expectedAuthoringRevision: nonnegativeSafeInteger(payload?.expectedAuthoringRevision),
  };
  return invoke(APP_METHODS.describePresentation, request)
    .then(normalizePresentationResult)
    .catch(() => normalizePresentationResult({ ok: false, failure: 'runtime-context-ended' }));
}

function normalizeAddCharacterPayload(payload) {
  const source = payload && typeof payload === 'object' ? payload : {};
  return {
    name: typeof source.name === 'string' ? source.name : '',
    intelligence: Number.isInteger(source.intelligence) ? source.intelligence : 0,
    hackerPerkAvailable: typeof source.hackerPerkAvailable === 'boolean'
      ? source.hackerPerkAvailable
      : undefined,
    expectedRevision: Number.isSafeInteger(source.expectedRevision) && source.expectedRevision >= 0
      ? source.expectedRevision
      : 0,
  };
}

function normalizeUpdateCharacterPayload(payload) {
  const source = payload && typeof payload === 'object' ? payload : {};
  return {
    characterId: typeof source.characterId === 'string' ? source.characterId : '',
    name: typeof source.name === 'string' ? source.name : '',
    intelligence: Number.isInteger(source.intelligence) ? source.intelligence : 0,
    hackerPerkAvailable: typeof source.hackerPerkAvailable === 'boolean'
      ? source.hackerPerkAvailable
      : undefined,
    expectedRevision: Number.isSafeInteger(source.expectedRevision) && source.expectedRevision >= 0
      ? source.expectedRevision
      : 0,
  };
}

function normalizeDeleteCharacterPayload(payload) {
  const source = payload && typeof payload === 'object' ? payload : {};
  return {
    characterId: typeof source.characterId === 'string' ? source.characterId : '',
    expectedRevision: Number.isSafeInteger(source.expectedRevision) && source.expectedRevision >= 0
      ? source.expectedRevision
      : 0,
  };
}

const AUTHORING_CHANGE_ACTORS = new Set(['overseer', 'agent']);
const MAX_AUTHORING_CHANGE_LABEL = 80;

// normalizeAuthoringChange passes the attribution of an authoring save only
// with an allowlisted actor, a bounded label, and safe revisions; anything
// else reads as no attribution, so the event is applied as before.
function normalizeAuthoringChange(change) {
  if (!change || typeof change !== 'object') return null;
  const { actor, label, previousAuthoringRevision, authoringRevision } = change;
  if (!AUTHORING_CHANGE_ACTORS.has(actor) || typeof label !== 'string') return null;
  if ([...label].length > MAX_AUTHORING_CHANGE_LABEL) return null;
  if (!Number.isSafeInteger(previousAuthoringRevision) || previousAuthoringRevision < 0) return null;
  if (!Number.isSafeInteger(authoringRevision) || authoringRevision <= previousAuthoringRevision) return null;
  return Object.freeze({ actor, label, previousAuthoringRevision, authoringRevision });
}

// normalizeDocumentChange passes the announcement of a session or player
// configuration Claude opened or created only with a safe authoring revision
// and, for an opened session, its file; anything else reads as no
// announcement, so the event is applied as before.
function normalizeDocumentChange(change) {
  if (!change || typeof change !== 'object') return null;
  const { opened, filePath, authoringRevision } = change;
  if (typeof opened !== 'boolean' || !Number.isSafeInteger(authoringRevision) || authoringRevision < 1) return null;
  if (opened && (typeof filePath !== 'string' || !filePath)) return null;
  return Object.freeze({ opened, filePath: opened ? filePath : '', authoringRevision });
}

function normalizeSessionStateEvent(event) {
  const value = event && typeof event === 'object' ? event : {};
  return Object.freeze({
    revision: Number.isSafeInteger(value.revision) ? value.revision : 0,
    session: normalizePortableSession(value.session),
    authoringChange: normalizeAuthoringChange(value.authoringChange),
    documentChange: normalizeDocumentChange(value.documentChange),
  });
}

// The session check's closed finding kinds with the severity of each, and
// the severity each list of the report holds
// (fallout.terminal.agent.v1.FindingKind and FindingSeverity).
const SESSION_FINDING_KINDS = Object.freeze({
  validation: 'problem',
  'unrecoverable-block': 'problem',
  'group-membership': 'problem',
  'player-config-missing': 'problem',
  'character-field': 'problem',
  'unreached-state': 'note',
  'unused-transition': 'note',
  'empty-content': 'note',
});
const SESSION_FINDING_SEVERITIES = Object.freeze({ problems: 'problem', notes: 'note' });
const SESSION_FINDING_ITEMS = Object.freeze([
  'terminalId', 'nodeId', 'groupId', 'deviceId', 'stateId', 'transitionId', 'conditionId', 'characterId',
]);

// normalizeSessionFindings keeps the findings of one list of the report
// whose kind is allowlisted and whose severity is both the kind's and the
// list's; anything else is dropped.
function normalizeSessionFindings(findings, severity) {
  if (!Array.isArray(findings)) return Object.freeze([]);
  const normalized = [];
  for (const finding of findings) {
    if (!finding || typeof finding !== 'object') continue;
    if (!Object.hasOwn(SESSION_FINDING_KINDS, finding.kind)) continue;
    if (finding.severity !== severity || SESSION_FINDING_KINDS[finding.kind] !== severity) continue;
    const value = { kind: finding.kind, severity, message: optionalString(finding.message) };
    for (const item of SESSION_FINDING_ITEMS) value[item] = optionalString(finding[item]);
    normalized.push(Object.freeze(value));
  }
  return Object.freeze(normalized);
}

// normalizeSessionCheckResult is the report of «ПРОВЕРИТЬ СЕССИЮ»: the
// checked revisions, the problems, and the notes. A check of no open session
// reports nothing.
function normalizeSessionCheckResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  if (value.ok !== true) {
    return Object.freeze({
      ok: false, sessionRevision: 0, authoringRevision: 0, problems: Object.freeze([]), notes: Object.freeze([]),
    });
  }
  return Object.freeze({
    ok: true,
    sessionRevision: nonnegativeSafeInteger(value.sessionRevision),
    authoringRevision: nonnegativeSafeInteger(value.authoringRevision),
    problems: normalizeSessionFindings(value.problems, SESSION_FINDING_SEVERITIES.problems),
    notes: normalizeSessionFindings(value.notes, SESSION_FINDING_SEVERITIES.notes),
  });
}

const APPLICATION_UPDATE_STATES = new Set([
  'disabled',
  'idle',
  'checking',
  'current',
  'available',
  'deferred',
  'downloading',
  'verifying',
  'staging',
  'ready-to-restart',
  'applying',
  'failed',
]);
const APPLICATION_UPDATE_FAILURE_STAGES = new Set([
  'check',
  'download',
  'verify',
  'stage',
  'apply',
  'relaunch',
  'recovery',
]);
const APPLICATION_UPDATE_OFFER_DECISIONS = new Set(['accept', 'defer']);
const APPLICATION_UPDATE_RESTART_DECISIONS = new Set(['restart', 'postpone']);

function optionalString(value) {
  return typeof value === 'string' ? value : '';
}

function nonnegativeSafeInteger(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : 0;
}

function optionalNonnegativeSafeInteger(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
}

function normalizeApplicationUpdateSnapshot(snapshot) {
  const value = snapshot && typeof snapshot === 'object' ? snapshot : {};
  const rawState = optionalString(value.state);
  const state = APPLICATION_UPDATE_STATES.has(rawState) ? rawState : '';
  const rawFailedStage = optionalString(value.failedStage);
  return Object.freeze({
    revision: nonnegativeSafeInteger(value.revision),
    attemptId: optionalString(value.attemptId),
    state,
    installedVersion: optionalString(value.installedVersion),
    availableVersion: optionalString(value.availableVersion),
    releaseNotes: optionalString(value.releaseNotes),
    bytesDownloaded: nonnegativeSafeInteger(value.bytesDownloaded),
    downloadSize: optionalNonnegativeSafeInteger(value.downloadSize),
    failedStage: APPLICATION_UPDATE_FAILURE_STAGES.has(rawFailedStage) ? rawFailedStage : '',
    errorMessage: optionalString(value.errorMessage),
    recoveryAction: optionalString(value.recoveryAction),
  });
}

let latestApplicationUpdateSnapshot = null;

function retainLatestApplicationUpdateSnapshot(snapshot) {
  const candidate = normalizeApplicationUpdateSnapshot(snapshot);
  if (!latestApplicationUpdateSnapshot
    || candidate.revision > latestApplicationUpdateSnapshot.revision) {
    latestApplicationUpdateSnapshot = candidate;
  }
  return latestApplicationUpdateSnapshot;
}

function normalizeApplicationUpdateCommandResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  let error = typeof value.error === 'string' ? value.error : '';
  if (ok) error = '';
  if (!ok && !error) error = 'Application update command failed';
  return Object.freeze({
    ok,
    error,
    snapshot: retainLatestApplicationUpdateSnapshot(value.snapshot),
  });
}

function applicationUpdateCommand(binding, payload) {
  return command(binding, payload).then(normalizeApplicationUpdateCommandResult);
}

function normalizeApplicationUpdateDecisionPayload(payload, decisions) {
  const value = payload && typeof payload === 'object' ? payload : {};
  const decision = optionalString(value.decision);
  return {
    attemptId: optionalString(value.attemptId),
    decision: decisions.has(decision) ? decision : '',
  };
}

function monotonicRevision(value) {
  const revision = Number(value?.revision);
  return Number.isSafeInteger(revision) && revision >= 0 ? revision : 0;
}

const PUBLIC_ACCESS_STATES = Object.freeze({
  disabled: 'stopped',
  starting: 'starting',
  ready: 'ready',
  stopping: 'stopping',
  failed: 'error',
  stopped: 'stopped',
  error: 'error',
});
const SECRET_PRESENCES = new Set(['absent', 'present', 'unknown']);

function normalizePublicAccessSnapshot(snapshot) {
  const value = snapshot && typeof snapshot === 'object' ? snapshot : {};
  const rawPreferences = value.preferences && typeof value.preferences === 'object' ? value.preferences : {};
  const rawStatus = value.status && typeof value.status === 'object' ? value.status : {};
  const preferences = Object.freeze({
    version: Number.isInteger(rawPreferences.version) ? rawPreferences.version : 1,
    enabledPreference: rawPreferences.enabledPreference === true,
    reservedDomain: typeof rawPreferences.reservedDomain === 'string' ? rawPreferences.reservedDomain : '',
    username: typeof rawPreferences.username === 'string' && rawPreferences.username ? rawPreferences.username : 'players',
    providerTokenPresentHint: rawPreferences.providerTokenPresentHint === true,
    playerPasswordPresentHint: rawPreferences.playerPasswordPresentHint === true,
    revision: Number.isSafeInteger(rawPreferences.revision) ? rawPreferences.revision : 0,
  });
  const state = PUBLIC_ACCESS_STATES[rawStatus.state] ?? '';
  const status = Object.freeze({
    state,
    generation: Number.isSafeInteger(rawStatus.generation) ? rawStatus.generation : 0,
    settingsRevision: Number.isSafeInteger(rawStatus.settingsRevision)
      ? rawStatus.settingsRevision
      : preferences.revision,
    publicUrl: state === 'ready' && typeof rawStatus.publicUrl === 'string' ? rawStatus.publicUrl : '',
    errorCategory: state === 'error' && typeof rawStatus.errorCategory === 'string' ? rawStatus.errorCategory : '',
    errorMessage: state === 'error' && typeof rawStatus.errorMessage === 'string' ? rawStatus.errorMessage : '',
  });
  const presence = (candidate) => SECRET_PRESENCES.has(candidate) ? candidate : 'unknown';
  return Object.freeze({
    preferences,
    providerTokenPresence: presence(value.providerTokenPresence),
    playerPasswordPresence: presence(value.playerPasswordPresence),
    status,
  });
}

function normalizePublicAccessCommandResult(result) {
  const value = result && typeof result === 'object' ? result : {};
  const ok = value.ok === true;
  let error = typeof value.error === 'string' ? value.error : '';
  if (!ok && !error) error = 'Public access command failed';
  return Object.freeze({ ok, error, snapshot: normalizePublicAccessSnapshot(value.snapshot) });
}

let latestPublicAccessSnapshot = null;

function retainLatestPublicAccessSnapshot(snapshot) {
  if (!latestPublicAccessSnapshot) {
    latestPublicAccessSnapshot = snapshot;
    return snapshot;
  }
  const candidate = publicAccessVersion(snapshot);
  const latest = publicAccessVersion(latestPublicAccessSnapshot);
  if (versionIsNewer(candidate, latest) || (candidate[0] === latest[0] && candidate[1] === latest[1])) {
    latestPublicAccessSnapshot = snapshot;
  }
  return latestPublicAccessSnapshot;
}

function publicAccessCommand(binding, payload) {
  return command(binding, payload).then((value) => {
    const result = normalizePublicAccessCommandResult(value);
    return Object.freeze({
      ok: result.ok,
      error: result.error,
      snapshot: retainLatestPublicAccessSnapshot(result.snapshot),
    });
  });
}

function publicAccessVersion(snapshot) {
  return [snapshot.status.generation, snapshot.status.settingsRevision];
}

function versionIsNewer(candidate, baseline) {
  return candidate[0] > baseline[0] || (candidate[0] === baseline[0] && candidate[1] > baseline[1]);
}

function clearSecretMutationFields(value) {
  if (!value || typeof value !== 'object') return;
  if (Object.hasOwn(value, 'replacementProviderToken')) value.replacementProviderToken = '';
  if (Object.hasOwn(value, 'replacementPlayerPassword')) value.replacementPlayerPassword = '';
}

// ── Agent access («ПОМОЩНИК CLAUDE») ──
// Only allowlisted states and categories pass. The one-time connection
// command is handed to the caller of a command and never retained here.
const AGENT_ACCESS_STATES = new Set(['off', 'waiting', 'connected', 'failed']);
const AGENT_ACCESS_ERROR_CATEGORIES = new Set([
  'address_in_use',
  'secret_store_locked',
  'secret_store_denied',
  'secret_store_unavailable',
  'key_missing',
  'conflict',
  'internal',
]);

function nonnegativeCount(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : 0;
}

function normalizeAgentAccessSnapshot(snapshot) {
  const value = snapshot && typeof snapshot === 'object' ? snapshot : {};
  const state = AGENT_ACCESS_STATES.has(value.state) ? value.state : 'off';
  const lastRequestUnixMs = Number.isSafeInteger(value.lastRequestUnixMs) && value.lastRequestUnixMs > 0
    ? value.lastRequestUnixMs
    : null;
  return Object.freeze({
    state,
    errorCategory: state === 'failed' && AGENT_ACCESS_ERROR_CATEGORIES.has(value.errorCategory)
      ? value.errorCategory
      : '',
    address: typeof value.address === 'string' ? value.address : '',
    keyPresent: value.keyPresent === true,
    openConnections: nonnegativeCount(value.openConnections),
    lastRequestUnixMs,
    lastClient: lastRequestUnixMs !== null && typeof value.lastClient === 'string' ? value.lastClient : '',
    revision: nonnegativeCount(value.revision),
    waitingConfirmations: nonnegativeCount(value.waitingConfirmations),
  });
}

// A last-request update keeps the revision, so the request time orders
// snapshots of the same revision.
function agentAccessVersion(snapshot) {
  return [snapshot.revision, snapshot.lastRequestUnixMs ?? 0];
}

let latestAgentAccessSnapshot = null;

function retainLatestAgentAccessSnapshot(snapshot) {
  if (!latestAgentAccessSnapshot
    || !versionIsNewer(agentAccessVersion(latestAgentAccessSnapshot), agentAccessVersion(snapshot))) {
    latestAgentAccessSnapshot = snapshot;
  }
  return latestAgentAccessSnapshot;
}

// agentAccessCommand returns a plain object so the caller can drop the
// one-time connectionCommand as soon as it has shown it.
function agentAccessCommand(binding, request) {
  const payload = {
    expectedRevision: Number.isSafeInteger(request?.expectedRevision) && request.expectedRevision >= 0
      ? request.expectedRevision
      : 0,
  };
  return command(binding, payload).then((value) => {
    const result = value && typeof value === 'object' ? value : {};
    const ok = result.ok === true;
    let errorCategory = AGENT_ACCESS_ERROR_CATEGORIES.has(result.errorCategory) ? result.errorCategory : '';
    if (!ok && !errorCategory) errorCategory = 'internal';
    return {
      ok,
      errorCategory,
      snapshot: retainLatestAgentAccessSnapshot(normalizeAgentAccessSnapshot(result.snapshot)),
      connectionCommand: typeof result.connectionCommand === 'string' ? result.connectionCommand : '',
    };
  });
}

// The «Claude просит подтвердить» cards (043 contracts/desktop-bridge.md):
// each card keeps its ID, title, effect lines, and expiry, and a card
// without an ID or a valid expiry is dropped.
function normalizeAgentConfirmationCard(card) {
  if (!card || typeof card !== 'object' || typeof card.confirmationId !== 'string' || card.confirmationId === '') {
    return null;
  }
  const description = card.description && typeof card.description === 'object' ? card.description : {};
  const expiresAtMs = typeof description.expiresAt === 'string' ? Date.parse(description.expiresAt) : Number.NaN;
  if (!Number.isSafeInteger(expiresAtMs)) return null;
  return Object.freeze({
    confirmationId: card.confirmationId,
    title: typeof description.title === 'string' && description.title ? description.title : 'Claude просит подтвердить',
    effects: Object.freeze(Array.isArray(description.effects)
      ? description.effects.filter(line => typeof line === 'string')
      : []),
    expiresAtMs,
    createdUnixMs: Number.isSafeInteger(card.createdUnixMs) ? card.createdUnixMs : 0,
  });
}

function normalizeAgentConfirmations(payload) {
  const value = payload && typeof payload === 'object' ? payload : {};
  const cards = Array.isArray(value.cards) ? value.cards.map(normalizeAgentConfirmationCard).filter(Boolean) : [];
  return Object.freeze({ revision: nonnegativeCount(value.revision), cards: Object.freeze(cards) });
}

const AGENT_CONFIRMATION_DECISIONS = new Set(['confirm', 'decline']);
const AGENT_CONFIRMATION_OUTCOMES = new Set(['confirmed', 'stale', 'declined', 'expired', 'withdrawn', 'not_required']);

function decideAgentConfirmation(request) {
  const confirmationId = typeof request?.confirmationId === 'string' ? request.confirmationId : '';
  const decision = AGENT_CONFIRMATION_DECISIONS.has(request?.decision) ? request.decision : '';
  if (!confirmationId || !decision) {
    return Promise.resolve(Object.freeze({ ok: false, outcome: '', error: 'invalid agent confirmation decision' }));
  }
  return command(APP_METHODS.decideAgentConfirmation, { confirmationId, decision }).then((value) => {
    const result = value && typeof value === 'object' ? value : {};
    return Object.freeze({
      ok: result.ok === true,
      outcome: AGENT_CONFIRMATION_OUTCOMES.has(result.outcome) ? result.outcome : '',
      error: typeof result.error === 'string' ? result.error : '',
    });
  });
}

let latestServerInfo = null;

function normalizeServerInfo(payload) {
  if (!payload || typeof payload !== 'object') return null;
  const url = typeof payload.url === 'string' ? payload.url : '';
  const tunnel = Boolean(payload.tunnel);
  const previousLocalUrl = latestServerInfo?.localUrl
    || (latestServerInfo && !latestServerInfo.tunnel ? latestServerInfo.url : '');
  const suppliedLocalUrl = typeof payload.localUrl === 'string' ? payload.localUrl : '';
  latestServerInfo = Object.freeze({
    ip: typeof payload.ip === 'string' ? payload.ip : '',
    port: Number.isInteger(payload.port) ? payload.port : 0,
    url,
    localUrl: suppliedLocalUrl || (!tunnel ? url : previousLocalUrl),
    tunnel,
    tunnelError: typeof payload.tunnelError === 'string' ? payload.tunnelError : '',
  });
  return latestServerInfo;
}

function unwrapEvent(event) {
  return event && typeof event === 'object' && Object.hasOwn(event, 'data') ? event.data : event;
}

let runtimeStatusPromise = null;

function beginStatusSnapshotWhenReady() {
  if (runtimeStatusPromise || !requiredEvents.every(([name]) => eventSubscriptions.has(name))) return;
  runtimeStatusPromise = command(APP_METHODS.getRuntimeStatus);
  void runtimeStatusPromise.then((status) => {
    if (!status || status.ok === false) return;
    for (const [eventName, field] of requiredEvents) {
      for (const subscription of eventSubscriptions.get(eventName) ?? []) {
        if (!subscription.active || (subscription.eventReceived && !subscription.revisionOf)) continue;
        subscription.deliver(status[field]);
      }
    }
  });
}

function subscribe(eventName, statusField, callback, project = (payload) => payload, revisionOf = null) {
  if (typeof callback !== 'function') throw new TypeError(`${eventName} listener must be a function`);

  const bucket = eventSubscriptions.get(eventName) ?? new Set();
  eventSubscriptions.set(eventName, bucket);
  const subscription = {
    active: true,
    eventReceived: false,
    released: false,
    revisionOf,
    latestRevision: null,
    deliver(payload) {
      if (!this.active) return;
      const projected = project(payload);
      if (statusField === 'serverInfo' && projected == null) return;
      if (this.revisionOf) {
        const revision = this.revisionOf(projected);
        if (this.latestRevision != null && revision <= this.latestRevision) return;
        this.latestRevision = revision;
      }
      callback(projected);
    },
    releaseRuntime: () => {},
  };
  subscription.releaseRuntime = Events.On(eventName, (event) => {
    if (!subscription.active) return;
    subscription.eventReceived = true;
    subscription.deliver(unwrapEvent(event));
  });
  bucket.add(subscription);

  const unsubscribe = () => {
    if (!subscription.active) return;
    subscription.active = false;
    bucket.delete(subscription);
    subscriptions.delete(unsubscribe);
    if (!subscription.released) {
      subscription.released = true;
      subscription.releaseRuntime();
    }
  };
  subscriptions.add(unsubscribe);
  beginStatusSnapshotWhenReady();
  return unsubscribe;
}

const previousFacade = window.desktopAPI;
if (typeof previousFacade?.[DISPOSE] === 'function') previousFacade[DISPOSE]();

const desktopAPI = {
  onServerInfo: (callback) => subscribe('server-info', 'serverInfo', callback, normalizeServerInfo),
  onClientCount: (callback) => subscribe('client-count', 'clientCount', callback),
  onHackState: (callback) => subscribe('hack-state', 'hackState', callback),
  onCoordinationState: (callback) => subscribe(
    'coordination-state', 'coordinationState', callback, normalizeCoordinationState, monotonicRevision,
  ),
  onSessionState: (callback) => subscribe('session-state', null, callback, normalizeSessionStateEvent),
  onPublicAccessStatus: (callback) => {
    if (typeof callback !== 'function') throw new TypeError('public-access-status listener must be a function');
    let active = true;
    let released = false;
    let latestEventVersion = [-1, -1];
    const releaseRuntime = Events.On('public-access-status', (event) => {
      if (!active) return;
      const snapshot = normalizePublicAccessSnapshot(unwrapEvent(event));
      const candidate = publicAccessVersion(snapshot);
      if (!versionIsNewer(candidate, latestEventVersion)) return;
      latestEventVersion = candidate;
      callback(retainLatestPublicAccessSnapshot(snapshot));
    });
    void command(APP_METHODS.getPublicAccess).then((value) => {
      if (!active || value?.ok === false) return;
      const snapshot = normalizePublicAccessSnapshot(value);
      const candidate = publicAccessVersion(snapshot);
      if (latestEventVersion[0] >= 0 && !versionIsNewer(candidate, latestEventVersion)) return;
      callback(retainLatestPublicAccessSnapshot(snapshot));
    });
    const unsubscribe = () => {
      if (!active) return;
      active = false;
      subscriptions.delete(unsubscribe);
      if (!released) {
        released = true;
        releaseRuntime();
      }
    };
    subscriptions.add(unsubscribe);
    return unsubscribe;
  },
  onAgentAccessStatus: (callback) => {
    if (typeof callback !== 'function') throw new TypeError('agent-access-status listener must be a function');
    const listener = { active: true };
    let delivered = null;
    const deliver = (snapshot) => {
      if (!listener.active) return;
      const candidate = agentAccessVersion(snapshot);
      if (delivered && !versionIsNewer(candidate, delivered)) return;
      delivered = candidate;
      callback(retainLatestAgentAccessSnapshot(snapshot));
    };
    const releaseRuntime = Events.On('agent-access-status', (event) => {
      deliver(normalizeAgentAccessSnapshot(unwrapEvent(event)));
    });
    void command(APP_METHODS.getAgentAccess).then((value) => {
      if (value?.ok === false) return;
      deliver(normalizeAgentAccessSnapshot(value));
    });
    return trackRuntimeListener(listener, releaseRuntime);
  },
  // onAgentConfirmations delivers each newer set of Overseer cards. There
  // is no read method: cards arrive only with agent-confirmations events.
  onAgentConfirmations: (callback) => {
    if (typeof callback !== 'function') throw new TypeError('agent-confirmations listener must be a function');
    const listener = { active: true };
    let delivered = -1;
    const releaseRuntime = Events.On('agent-confirmations', (event) => {
      if (!listener.active) return;
      const confirmations = normalizeAgentConfirmations(unwrapEvent(event));
      if (confirmations.revision <= delivered) return;
      delivered = confirmations.revision;
      callback(confirmations);
    });
    return trackRuntimeListener(listener, releaseRuntime);
  },
  onApplicationUpdateStatus: (callback) => {
    if (typeof callback !== 'function') {
      throw new TypeError('application-update-status listener must be a function');
    }
    let active = true;
    let released = false;
    let latestDeliveredRevision = -1;
    const deliver = (value) => {
      if (!active) return;
      const snapshot = retainLatestApplicationUpdateSnapshot(value);
      if (snapshot.revision <= latestDeliveredRevision) return;
      latestDeliveredRevision = snapshot.revision;
      callback(snapshot);
    };
    const releaseRuntime = Events.On('application-update-status', (event) => {
      deliver(unwrapEvent(event));
    });
    void command(APP_METHODS.getApplicationUpdateStatus).then(deliver);
    const unsubscribe = () => {
      if (!active) return;
      active = false;
      subscriptions.delete(unsubscribe);
      if (!released) {
        released = true;
        releaseRuntime();
      }
    };
    subscriptions.add(unsubscribe);
    return unsubscribe;
  },
  getRuntimeStatus: () => {
    beginStatusSnapshotWhenReady();
    return runtimeStatusPromise ?? command(APP_METHODS.getRuntimeStatus);
  },
  openUrl: (url) => command(APP_METHODS.openUrl, url),
  openLogLocation: () => command(APP_METHODS.openLogLocation),
  writeClipboardText,
  openSession: () => command(APP_METHODS.openSession).then(normalizeSessionResult),
  newSession: () => command(APP_METHODS.newSession).then(normalizeSessionResult),
  saveAuthoring: saveAuthoringCommand,
  resetScene: resetSceneCommand,
  describePresentation: describePresentationCommand,
  loadReferencedPlayerConfig: () => playerConfigCommand(APP_METHODS.loadReferencedPlayerConfig),
  newPlayerConfig: () => playerConfigCommand(APP_METHODS.newPlayerConfig),
  openPlayerConfig: () => playerConfigCommand(APP_METHODS.openPlayerConfig),
  requestTerminalActivation: (payload) => switchCommand(APP_METHODS.requestTerminalActivation, payload),
  requestTerminalClear: () => switchCommand(APP_METHODS.requestTerminalClear),
  resolveTerminalSwitch: (payload) => switchCommand(APP_METHODS.resolveTerminalSwitch, payload),
  resolveCommandExecution: (payload) => command(APP_METHODS.resolveCommandExecution, {
    requestId: typeof payload?.requestId === 'string' ? payload.requestId : '',
    decision: payload?.decision === 'approve' || payload?.decision === 'reject'
      ? payload.decision
      : '',
  }).then(normalizeCommandExecutionResult),
  resolveTerminalNavigation: (payload) => command(APP_METHODS.resolveTerminalNavigation, {
    requestId: typeof payload?.requestId === 'string' ? payload.requestId : '',
    decision: payload?.decision === 'approve' || payload?.decision === 'reject' ? payload.decision : '',
  }).then(normalizeTerminalNavigationResult),
  forceHackSuccess: () => command(APP_METHODS.forceHackSuccess),
  resetFailedHack: (payload) => command(APP_METHODS.resetFailedHack, payload),
  resetCommandState: (payload) => sessionStateCommand(APP_METHODS.resetCommandState, {
    terminalId: typeof payload?.terminalId === 'string' ? payload.terminalId : '',
    commandId: typeof payload?.commandId === 'string' ? payload.commandId : '',
  }),
  replaceTerminalGroups: replaceTerminalGroupsCommand,
  inspectFacilityDependencies: inspectFacilityDependenciesCommand,
  previewFacility: previewFacilityCommand,
  resetFacilityDevice: payload => facilityMutationCommand(
    APP_METHODS.resetFacilityDevice,
    payload,
    normalizeFacilityDeviceResetPayload,
    'device-reset',
  ),
  applyFacilityDeviceTransition: payload => facilityMutationCommand(
    APP_METHODS.applyFacilityDeviceTransition,
    payload,
    normalizeFacilityDeviceTransitionPayload,
    'device-transition',
  ),
  forceFacilityDeviceState: payload => facilityMutationCommand(
    APP_METHODS.forceFacilityDeviceState,
    payload,
    normalizeFacilityDeviceForcePayload,
    'device-force',
  ),
  setFacilityConditionActive: payload => facilityMutationCommand(
    APP_METHODS.setFacilityConditionActive,
    payload,
    normalizeFacilityConditionActivePayload,
    'condition-active',
  ),
  addCharacter: (payload) => command(APP_METHODS.addCharacter, normalizeAddCharacterPayload(payload)),
  updateCharacter: (payload) => command(APP_METHODS.updateCharacter, normalizeUpdateCharacterPayload(payload)),
  deleteCharacter: (payload) => command(APP_METHODS.deleteCharacter, normalizeDeleteCharacterPayload(payload)),
  renameLogicalSession: (payload) => command(APP_METHODS.renameLogicalSession, payload),
  assignCharacter: (payload) => command(APP_METHODS.assignCharacter, payload),
  releaseCharacter: (sessionId) => command(APP_METHODS.releaseCharacter, sessionId),
  moveCharacter: (payload) => command(APP_METHODS.moveCharacter, payload),
  setActiveController: (sessionId) => command(APP_METHODS.setActiveController, sessionId),
  startBroadcast: () => command(APP_METHODS.startBroadcast),
  endBroadcast: () => command(APP_METHODS.endBroadcast),
  getPublicAccess: () => command(APP_METHODS.getPublicAccess)
    .then(normalizePublicAccessSnapshot)
    .then(retainLatestPublicAccessSnapshot),
  copyPublicAccessCredentials: () => command(APP_METHODS.copyPublicAccessCredentials),
  savePublicAccessSettings: (request) => {
    const source = request && typeof request === 'object' ? request : {};
    const nativeRequest = {
      expectedRevision: Number.isSafeInteger(source.expectedRevision) ? source.expectedRevision : 0,
      enabledPreference: source.enabledPreference === true,
      reservedDomain: typeof source.reservedDomain === 'string' ? source.reservedDomain : '',
      username: typeof source.username === 'string' ? source.username : '',
      replacementProviderToken: typeof source.replacementProviderToken === 'string' ? source.replacementProviderToken : '',
      deleteProviderToken: source.deleteProviderToken === true,
      replacementPlayerPassword: typeof source.replacementPlayerPassword === 'string' ? source.replacementPlayerPassword : '',
      deletePlayerPassword: source.deletePlayerPassword === true,
    };
    const pending = publicAccessCommand(APP_METHODS.savePublicAccessSettings, nativeRequest);
    clearSecretMutationFields(nativeRequest);
    clearSecretMutationFields(source);
    return pending;
  },
  generatePlayerPassword: (request) => command(APP_METHODS.generatePlayerPassword, {
    expectedRevision: Number.isSafeInteger(request?.expectedRevision) ? request.expectedRevision : 0,
  }).then((result) => {
    const value = result && typeof result === 'object' ? result : {};
    return {
      ok: value.ok === true,
      error: typeof value.error === 'string' ? value.error : '',
      generatedPassword: typeof value.generatedPassword === 'string' ? value.generatedPassword : '',
      settingsRevision: Number.isSafeInteger(value.settingsRevision) ? value.settingsRevision : 0,
    };
  }),
  startPublicAccess: (request) => publicAccessCommand(APP_METHODS.startPublicAccess, {
    expectedRevision: Number.isSafeInteger(request?.expectedRevision) ? request.expectedRevision : 0,
  }),
  stopPublicAccess: (request) => publicAccessCommand(APP_METHODS.stopPublicAccess, {
    expectedRevision: Number.isSafeInteger(request?.expectedRevision) ? request.expectedRevision : 0,
  }),
  getAgentAccess: () => command(APP_METHODS.getAgentAccess)
    .then(normalizeAgentAccessSnapshot)
    .then(retainLatestAgentAccessSnapshot),
  enableAgentAccess: (request) => agentAccessCommand(APP_METHODS.enableAgentAccess, request),
  disableAgentAccess: (request) => agentAccessCommand(APP_METHODS.disableAgentAccess, request),
  replaceAgentAccessKey: (request) => agentAccessCommand(APP_METHODS.replaceAgentAccessKey, request),
  decideAgentConfirmation,
  checkSession: () => command(APP_METHODS.checkSession).then(normalizeSessionCheckResult),
  resolveApplicationUpdateOffer: (payload) => applicationUpdateCommand(
    APP_METHODS.resolveApplicationUpdateOffer,
    normalizeApplicationUpdateDecisionPayload(payload, APPLICATION_UPDATE_OFFER_DECISIONS),
  ),
  resolveApplicationUpdateRestart: (payload) => applicationUpdateCommand(
    APP_METHODS.resolveApplicationUpdateRestart,
    normalizeApplicationUpdateDecisionPayload(payload, APPLICATION_UPDATE_RESTART_DECISIONS),
  ),
};

Object.defineProperty(desktopAPI, DISPOSE, {
  value: () => {
    for (const unsubscribe of [...subscriptions]) unsubscribe();
  },
});

Object.defineProperty(window, 'desktopAPI', {
  value: Object.freeze(desktopAPI),
  configurable: true,
});
