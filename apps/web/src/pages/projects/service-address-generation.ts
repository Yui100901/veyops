import { post } from '../../api';

type GeneratedServiceAddress = { serverId: string; name: string; url: string };

export async function generateServiceAddresses(
  projectId: string,
  serverIds: string[],
  protocol: 'http' | 'https',
  port: number,
) {
  const { addresses } = await post<{ addresses: GeneratedServiceAddress[] }>(
    `/projects/${encodeURIComponent(projectId)}/services/generate-addresses`,
    { serverIds, protocol, port },
  );
  return addresses;
}
