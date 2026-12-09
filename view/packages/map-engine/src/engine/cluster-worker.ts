import { answerClusterRequest, answerTransfer, type ClusterRequest } from "./cluster-logic";

addEventListener("message", ({ data }: MessageEvent<ClusterRequest>) => {
  const answer = answerClusterRequest(data);

  postMessage(answer, { transfer: answerTransfer(answer) });
});
