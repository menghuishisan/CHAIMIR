ARG EVM_GETH_IMAGE=invalid.invalid/runtime/evm-geth:required
FROM ${EVM_GETH_IMAGE} AS generate
RUN geth --mainnet dumpgenesis > /tmp/genesis.json \
    && geth --datadir /tmp/mainnet --db.engine leveldb --state.scheme hash init /tmp/genesis.json

FROM ${EVM_GETH_IMAGE}
LABEL org.opencontainers.image.title="base/ethereum-genesis"
COPY snapshot.json /snapshot/snapshot.json
COPY --chown=1000:1000 --from=generate /tmp/mainnet/geth/chaindata/ /snapshot/chaindata/
RUN chaimir-evm-history --snapshot /snapshot --verify
ENTRYPOINT ["chaimir-evm-history", "--snapshot", "/snapshot", "--check"]
