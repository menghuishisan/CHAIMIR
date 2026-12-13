import { Ping } from "../generated/Probe/Probe";
import { PingEvent } from "../generated/schema";

export function handlePing(event: Ping): void {
  const item = new PingEvent(event.transaction.hash.toHexString() + "-" + event.logIndex.toString());
  item.value = event.params.value;
  item.blockNumber = event.block.number;
  item.transactionHash = event.transaction.hash;
  item.save();
}
