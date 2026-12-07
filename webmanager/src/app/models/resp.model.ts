import { IfaceModel } from './iface.model';
import { SocketModel } from './socket.model';

export interface ReplicationGroup {
    name: string;
    validated: number;
    sent: number;
    extraCopies: number;
    paths: {name: string; address: string; validated: boolean; tx: number; rx: number}[];
}

export interface RespModel {
    replication?: ReplicationGroup[];
    type: string,
    version: string,
    listenAddress: string,
    dstAddress?: string,
    interfaces?: IfaceModel[],
    sockets?: SocketModel[],
    description?: string
}
