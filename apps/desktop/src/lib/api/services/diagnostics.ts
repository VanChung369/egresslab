import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeDiagnostics } from '../schemas/diagnostics';

export const getDiagnostics = () => request(endpoints.diagnostics, decodeDiagnostics);
