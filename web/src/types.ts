export type EventRow = Record<string, unknown>;

export interface QueryPosition {
  line: number;
  column: number;
}

export interface QueryError {
  error?: string;
  message?: string;
  position?: QueryPosition;
  retryAfterMs?: number;
}

export interface QueryVisualization {
  type: string;
  properties?: Record<string, unknown>;
}

export interface QueryResult {
  columns: string[];
  rows: EventRow[];
  rowCount: number;
  durationMs: number;
  visualization?: QueryVisualization;
  /** Set when the server returned only part of the result, and why. */
  truncated?: 'rows' | 'size';
  rowLimit?: number;
}

export interface FieldMetadata {
  path: string;
  type: string;
}

export interface FieldGroup {
  table: string;
  fields: FieldMetadata[];
}

export interface FieldsResponse {
  common: FieldMetadata[];
  tables: FieldGroup[];
}

export interface SchemaResponse {
  challengeName?: string;
  /** Earliest and latest event times, when there are events. */
  timeSpan?: { start: string; end: string };
  functions?: string[];
  tables?: SchemaTable[];
}

export interface SchemaTable {
  name: string;
  description: string;
  eventCount?: number;
}

export interface SavedQuery {
  id: string;
  name: string;
  query: string;
  savedAt: string;
}

export interface QueryHistoryItem {
  query: string;
  runAt: string;
}

export interface InvestigationQuestion {
  id: string;
  title: string;
  prompt: string;
  solved: boolean;
  answer?: string;
}

export interface ChallengeState {
  questions: InvestigationQuestion[];
  solvedQuestions: number;
  totalQuestions: number;
  completed: boolean;
  flag?: string;
}

export interface AnswerResponse {
  correct: boolean;
  alreadySolved?: boolean;
  /** The cooldown a wrong answer started, in milliseconds. */
  retryAfterMs?: number;
  state: ChallengeState;
}
