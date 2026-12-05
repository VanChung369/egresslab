import {
  healths,
  nodeKinds,
  type TopologyEdge,
  type TopologyNode,
  type TopologyView
} from '$lib/types/topology';
import { array, object, oneOf, optional, string, timestamp } from '../decode';

const decodeNode = object<TopologyNode>({
  id: string,
  kind: oneOf(nodeKinds),
  label: string,
  detail: optional(string),
  state: string,
  health: oneOf(healths),
  profile_id: optional(string),
  runtime_id: optional(string),
  endpoint_id: optional(string),
  reservation_id: optional(string),
  error_code: optional(string)
});

const decodeEdge = object<TopologyEdge>({ from: string, to: string, health: oneOf(healths) });

export const decodeTopology = object<TopologyView>({
  observed_at: optional(timestamp),
  error_code: optional(string),
  nodes: array(decodeNode),
  edges: array(decodeEdge)
});
