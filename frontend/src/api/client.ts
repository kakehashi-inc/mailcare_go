import { API_BASE, RETRY_503_DELAY_MS, WEB_BASE } from '../constants';
import type { ParseKeys } from 'i18next';
import i18n from '../i18n/i18n';
import type {
    BounceDTO,
    CurrentUserResponse,
    DashboardDTO,
    GroupDTO,
    GroupDetailResponse,
    GroupListResponse,
    GroupResponse,
    GroupScope,
    GroupSort,
    GroupState,
    Health,
    JobDTO,
    JobHistoryParams,
    JobHistoryResponse,
    JobInput,
    JobSubmitResult,
    LoginInput,
    LoginResponse,
    MailboxDTO,
    MailboxInput,
    MailboxResponse,
    MessageDetailResponse,
    MessageKind,
    MessageListResponse,
    NotificationSettingsDTO,
    NotificationSettingsInput,
    NotificationTestInput,
    ProbeFilter,
    ProbeListResponse,
    ProbeMailDTO,
    ProbeSettingsDTO,
    ProbeSettingsInput,
    ProfileInput,
    ProviderStatus,
    SettingsDTO,
    SettingsInput,
    SetupInput,
    SetupStatus,
    TokenCreateResponse,
    TokenDTO,
    TokenInput,
    UserDTO,
    UserInput,
    UserResponse,
    UserUpdateInput,
} from '../types';

/** A key of the language files. */
export type MessageKey = ParseKeys;

/**
 * Raised for any non-2xx response, or with status 0 when the network failed.
 * key (a full key of the language files) and params come from the server
 * ({"key", "params"}); the page shows t(key, params).
 */
export class ApiError extends Error {
    status: number;
    key: MessageKey;
    params: Record<string, unknown>;
    constructor(status: number, key: MessageKey, params: Record<string, unknown> = {}) {
        super(key);
        this.name = 'ApiError';
        this.status = status;
        this.key = key;
        this.params = params;
    }
    get isUnauthorized(): boolean {
        return this.status === 401;
    }
    get isForbidden(): boolean {
        return this.status === 403;
    }
    get isNetwork(): boolean {
        return this.status === 0;
    }
}

/**
 * Called on every 401 unless the request opted out. The AuthProvider installs
 * a handler that clears the session and navigates to /login with the current
 * location as "next"; before it is installed a hard redirect is the fallback.
 */
let unauthorizedHandler: () => void = () => {
    const here = window.location.pathname + window.location.search;
    if (!here.startsWith('/login') && !here.startsWith('/setup')) {
        window.location.assign(`/login?next=${encodeURIComponent(here)}`);
    }
};

export function setUnauthorizedHandler(handler: () => void): void {
    unauthorizedHandler = handler;
}

interface RequestOptions {
    /** Do not trigger the unauthorized handler on 401 (used by /me probes and login). */
    silent401?: boolean;
}

function sleep(ms: number): Promise<void> {
    return new Promise(resolve => window.setTimeout(resolve, ms));
}

/** The message of a response that carries none (e.g. a proxy error page). */
function statusKey(status: number): MessageKey {
    switch (status) {
        case 401:
            return 'system.unauthorized';
        case 403:
            return 'system.forbidden';
        case 404:
            return 'system.notFound';
        case 503:
            return 'system.unavailable';
        default:
            return 'system.internal';
    }
}

async function readError(res: Response): Promise<ApiError> {
    try {
        const body = await res.json();
        if (body && typeof body.key === 'string' && i18n.exists(body.key)) {
            return new ApiError(res.status, body.key as MessageKey, body.params ?? {});
        }
    } catch {
        // The body is not JSON.
    }
    return new ApiError(res.status, statusKey(res.status));
}

async function request<T>(url: string, init: RequestInit = {}, opts: RequestOptions = {}): Promise<T> {
    let res: Response;
    const doFetch = async (): Promise<Response> => {
        try {
            return await fetch(url, { credentials: 'same-origin', ...init });
        } catch {
            throw new ApiError(0, 'system.network');
        }
    };
    res = await doFetch();
    if (res.status === 503) {
        // The server is starting up (or restarting): retry exactly once.
        await sleep(RETRY_503_DELAY_MS);
        res = await doFetch();
    }
    if (res.status === 401 && !opts.silent401) {
        unauthorizedHandler();
    }
    if (!res.ok) {
        throw await readError(res);
    }
    if (res.status === 204 || res.headers.get('content-length') === '0') {
        return undefined as T;
    }
    const text = await res.text();
    if (!text) return undefined as T;
    return JSON.parse(text) as T;
}

/**
 * Request options for a state-changing call. The JSON content type is sent
 * even without a body: the server refuses writes declared as anything else
 * (its cross-site request forgery defence), and a bare POST or DELETE would
 * otherwise carry no type at all.
 */
function json(method: string, body?: unknown): RequestInit {
    return {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: body === undefined ? undefined : JSON.stringify(body),
    };
}

function api(path: string): string {
    return `${API_BASE}${path}`;
}

function query(params: Record<string, string | number | boolean | undefined>): string {
    const sp = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) {
        if (v === undefined || v === '' || v === false) continue;
        sp.set(k, v === true ? '1' : String(v));
    }
    const s = sp.toString();
    return s ? `?${s}` : '';
}

// --- Public / auth ---

export function getHealth(): Promise<Health> {
    return request<Health>(api('/health'));
}

export function getSetupStatus(): Promise<SetupStatus> {
    return request<SetupStatus>(api('/setup'));
}

export function setup(input: SetupInput): Promise<LoginResponse> {
    return request<LoginResponse>(`${WEB_BASE}/setup`, json('POST', input), { silent401: true });
}

export function login(input: LoginInput): Promise<LoginResponse> {
    return request<LoginResponse>(`${WEB_BASE}/login`, json('POST', input), { silent401: true });
}

export function logout(): Promise<void> {
    return request<void>(`${WEB_BASE}/logout`, json('POST'), { silent401: true });
}

export function getCurrentUser(): Promise<CurrentUserResponse> {
    return request<CurrentUserResponse>(api('/me'), {}, { silent401: true });
}

export function changeCurrentUserPassword(current_password: string, new_password: string): Promise<void> {
    return request<void>(api('/me/password'), json('PUT', { current_password, new_password }));
}

/** Changes the profile fields of the caller (display name, email, language, time zone, theme); returns the updated user. */
export async function updateCurrentUserProfile(input: ProfileInput): Promise<UserDTO> {
    const r = await request<UserResponse>(api('/me/profile'), json('PUT', input));
    return r.user;
}

// --- Dashboard ---

export function getDashboard(): Promise<DashboardDTO> {
    return request<DashboardDTO>(api('/dashboard'));
}

// --- Mailboxes ---

/** Mailbox list. Pass withStats to include per-mailbox counters (an extra query for the server). */
export async function listMailboxes(withStats = false): Promise<MailboxDTO[]> {
    const r = await request<{ mailboxes: MailboxDTO[] }>(api(`/mailboxes${query({ stats: withStats })}`));
    return r.mailboxes ?? [];
}

// Single-object endpoints wrap the DTO ({mailbox: ...}); the client unwraps it.
export async function createMailbox(input: MailboxInput): Promise<MailboxDTO> {
    const r = await request<MailboxResponse>(api('/mailboxes'), json('POST', input));
    return r.mailbox;
}

export async function getMailbox(id: number): Promise<MailboxDTO> {
    const r = await request<MailboxResponse>(api(`/mailboxes/${id}`));
    return r.mailbox;
}

export async function updateMailbox(id: number, input: MailboxInput): Promise<MailboxDTO> {
    const r = await request<MailboxResponse>(api(`/mailboxes/${id}`), json('PUT', input));
    return r.mailbox;
}

export function deleteMailbox(id: number, keepData: boolean): Promise<void> {
    return request<void>(api(`/mailboxes/${id}${query({ keep_data: keepData })}`), json('DELETE'));
}

export function testMailbox(input: MailboxInput): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(api('/mailboxes/test'), json('POST', input));
}

/** Queues a sync job (fetch, group, analyze) for one mailbox. */
export function syncMailbox(id: number): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(api(`/mailboxes/${id}/sync`), json('POST'));
}

// --- Groups (alerts) ---

export interface GroupListParams {
    /** Defaults to "actionable" on the server. */
    scope?: GroupScope;
    state?: GroupState | '';
    /** '1' = only the resolved / ignored groups sent back for a re-check, '0' = only the others. */
    recheck?: '1' | '0';
    category?: string;
    responsible?: string;
    q?: string;
    /** Order within a state; omitted = last seen, newest first. */
    sort?: GroupSort;
    page?: number;
    per_page?: number;
}

export function listGroups(mailboxId: number, params: GroupListParams = {}): Promise<GroupListResponse> {
    return request<GroupListResponse>(api(`/mailboxes/${mailboxId}/groups${query({ ...params })}`));
}

export function getGroup(mailboxId: number, key: string): Promise<GroupDetailResponse> {
    return request<GroupDetailResponse>(api(`/mailboxes/${mailboxId}/groups/${encodeURIComponent(key)}`));
}

/** A state change: the code chosen (required for resolved and ignored) and the details written with it. */
export interface GroupStateInput {
    state: GroupState;
    reason?: string;
    note?: string;
}

/** Changes the group state and returns the updated group ({group: ...} unwrapped). */
export async function setGroupState(mailboxId: number, key: string, input: GroupStateInput): Promise<GroupDTO> {
    const r = await request<GroupResponse>(
        api(`/mailboxes/${mailboxId}/groups/${encodeURIComponent(key)}/state`),
        json('PUT', input)
    );
    return r.group;
}

export function analyzeGroup(mailboxId: number, key: string): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(
        api(`/mailboxes/${mailboxId}/groups/${encodeURIComponent(key)}/analyze`),
        json('POST')
    );
}

/** URL of the PDF report of a group (overview and statistics, in the signed-in user's language and time zone). */
export function groupReportUrl(mailboxId: number, key: string): string {
    return api(`/mailboxes/${mailboxId}/groups/${encodeURIComponent(key)}/report`);
}

/** URL of the ZIP export of a group (report.json, README.md, and the files and index rows of every member mail). */
export function groupExportUrl(mailboxId: number, key: string): string {
    return api(`/mailboxes/${mailboxId}/groups/${encodeURIComponent(key)}/export`);
}

// --- Messages (mails) ---

export interface MessageListParams {
    q?: string;
    /** Omitted or 'all' = every message. */
    kind?: MessageKind;
    group?: string;
    page?: number;
    per_page?: number;
}

export function listMessages(mailboxId: number, params: MessageListParams = {}): Promise<MessageListResponse> {
    return request<MessageListResponse>(api(`/mailboxes/${mailboxId}/messages${query({ ...params })}`));
}

export function getMessage(mailboxId: number, key: string): Promise<MessageDetailResponse> {
    return request<MessageDetailResponse>(api(`/mailboxes/${mailboxId}/messages/${encodeURIComponent(key)}`));
}

/** URL of the n-th sanitized HTML section (1..html_count), for a sandboxed iframe. */
export function messageHtmlUrl(mailboxId: number, key: string, n: number): string {
    return api(`/mailboxes/${mailboxId}/messages/${encodeURIComponent(key)}/html/${n}`);
}

/** URL of the raw .eml download. */
export function messageRawUrl(mailboxId: number, key: string): string {
    return api(`/mailboxes/${mailboxId}/messages/${encodeURIComponent(key)}/raw`);
}

// --- Jobs ---

/** Every queued and running job, oldest first. */
export async function listActiveJobs(): Promise<JobDTO[]> {
    const r = await request<{ jobs: JobDTO[] }>(api(`/jobs${query({ state: 'active' })}`));
    return r.jobs ?? [];
}

/** One page of the finished jobs, the most recently finished first. */
export function listFinishedJobs(params: JobHistoryParams = {}): Promise<JobHistoryResponse> {
    return request<JobHistoryResponse>(api(`/jobs${query({ state: 'finished', ...params })}`));
}

export function createJob(input: JobInput): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(api('/jobs'), json('POST', input));
}

export async function getJob(id: number): Promise<JobDTO> {
    const r = await request<{ job: JobDTO }>(api(`/jobs/${id}`));
    return r.job;
}

export function cancelJob(id: number): Promise<void> {
    return request<void>(api(`/jobs/${id}`), json('DELETE'));
}

// --- Settings ---

export function getSettings(): Promise<SettingsDTO> {
    return request<SettingsDTO>(api('/settings'));
}

export function updateSettings(input: SettingsInput): Promise<SettingsDTO> {
    return request<SettingsDTO>(api('/settings'), json('PUT', input));
}

/** Asks the CLI of the provider for its models (admin). `refreshed` is false when the CLI gave no list. */
export function refreshAgentModels(provider: string): Promise<{ provider: ProviderStatus; refreshed: boolean }> {
    return request<{ provider: ProviderStatus; refreshed: boolean }>(
        api('/settings/agent-models'),
        json('POST', { provider })
    );
}

// --- Notifications (admin) ---

export function getNotificationSettings(): Promise<NotificationSettingsDTO> {
    return request<NotificationSettingsDTO>(api('/settings/notifications'));
}

/** Changes only the fields present in the input and returns the full settings. */
export function updateNotificationSettings(input: NotificationSettingsInput): Promise<NotificationSettingsDTO> {
    return request<NotificationSettingsDTO>(api('/settings/notifications'), json('PUT', input));
}

/** Sends a short SMTP check mail with the given connection values; without "to" the server uses the address of the caller. */
export function sendTestNotification(input: NotificationTestInput): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(api('/notifications/test'), json('POST', input));
}

/** Queues a notification job that sends the regular digest right away (when the send conditions are met). */
export function sendNotificationNow(): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(api('/notifications/send'), json('POST'));
}

// --- Users ---

export async function listUsers(): Promise<UserDTO[]> {
    const r = await request<{ users: UserDTO[] }>(api('/users'));
    return r.users ?? [];
}

export async function createUser(input: UserInput): Promise<UserDTO> {
    const r = await request<UserResponse>(api('/users'), json('POST', input));
    return r.user;
}

export async function updateUser(id: number, input: UserUpdateInput): Promise<UserDTO> {
    const r = await request<UserResponse>(api(`/users/${id}`), json('PUT', input));
    return r.user;
}

export function setUserPassword(id: number, new_password: string): Promise<void> {
    return request<void>(api(`/users/${id}/password`), json('PUT', { new_password }));
}

export function deleteUser(id: number): Promise<void> {
    return request<void>(api(`/users/${id}`), json('DELETE'));
}

// --- Tokens ---

export async function listTokens(): Promise<TokenDTO[]> {
    const r = await request<{ tokens: TokenDTO[] }>(api('/tokens'));
    return r.tokens ?? [];
}

export function createToken(input: TokenInput): Promise<TokenCreateResponse> {
    return request<TokenCreateResponse>(api('/tokens'), json('POST', input));
}

export function deleteToken(identifier: string): Promise<void> {
    return request<void>(api(`/tokens/${encodeURIComponent(identifier)}`), json('DELETE'));
}

export type { BounceDTO };

// --- Delivery probe ---

export function getProbeSettings(): Promise<ProbeSettingsDTO> {
    return request<ProbeSettingsDTO>(api('/settings/probe'));
}

/** Changes only the fields present in the input and returns the full settings. */
export function updateProbeSettings(input: ProbeSettingsInput): Promise<ProbeSettingsDTO> {
    return request<ProbeSettingsDTO>(api('/settings/probe'), json('PUT', input));
}

/** Tries the probe server with the saved settings and the given values (the stored password only for the saved connection). */
export function testProbeServer(input: ProbeSettingsInput): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(api('/settings/probe/test'), json('POST', input));
}

/** Sends a test mail through the probe SMTP server of a mailbox form to the probe address. */
export function testMailboxProbe(input: MailboxInput): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(api('/mailboxes/probe-test'), json('POST', input));
}

export interface ProbeListParams {
    filter?: ProbeFilter;
    mailbox_id?: number;
    page?: number;
    per_page?: number;
}

export function listProbes(params: ProbeListParams = {}): Promise<ProbeListResponse> {
    return request<ProbeListResponse>(api(`/probes${query({ ...params })}`));
}

/** Closes an open probe mail by hand with a reason and optional details; returns the updated mail. */
export async function resolveProbe(id: number, reason: string, note: string): Promise<ProbeMailDTO> {
    const r = await request<{ probe: ProbeMailDTO }>(api(`/probes/${id}/resolve`), json('PUT', { reason, note }));
    return r.probe;
}

/** Queues a probe send now (recorded without a send time). */
export function sendProbesNow(): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(api('/probes/send'), json('POST'));
}

/** Queues an arrival check now. */
export function checkProbesNow(): Promise<JobSubmitResult> {
    return request<JobSubmitResult>(api('/probes/check'), json('POST'));
}
