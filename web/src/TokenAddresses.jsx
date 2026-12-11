import React, { useState } from "react";
import { Switch, Typography } from "antd";
import { clientConfig, mcpAddresses } from "./mcpUrls.mjs";
import { AllInstancesIcon, ConfigIcon, InstanceIcon } from "./icons.jsx";

const { Paragraph, Text } = Typography;

// TokenAddresses lists the addresses that carry a new token in the path,
// ready to paste into a client that takes only an address, and the client
// config that names them. The switch gives SSE addresses for legacy clients.
// The addresses start with the origin the browser reached the server at, so
// they also hold behind a reverse proxy. ids are the instances the token
// reaches; all says it reaches every instance, so the gateway does too.
export default function TokenAddresses({ token, ids, all = true }) {
  const [sse, setSSE] = useState(false);
  const addresses = mcpAddresses(
    location.origin,
    token,
    ids,
    sse ? "sse" : "mcp",
  );
  const rows = [
    {
      key: "gateway",
      icon: <AllInstancesIcon />,
      label: all ? "All instances" : "Every instance it reaches",
      url: addresses.gateway,
    },
    ...addresses.instances.map(({ id, url }) => ({
      key: "db-" + id,
      icon: <InstanceIcon />,
      label: id,
      url,
    })),
  ];
  const config = clientConfig(addresses);
  return (
    <div className="token-addresses" data-testid="token-addresses">
      <Paragraph>
        Clients that take only an address can use one of these. Each carries the
        token, so keep it as secret as the token.
      </Paragraph>
      <label>
        <Switch
          size="small"
          checked={sse}
          onChange={setSSE}
          data-testid="token-addresses-sse"
        />{" "}
        SSE addresses, for clients without Streamable HTTP
      </label>
      {rows.map(({ key, icon, label, url }) => (
        <Paragraph key={key} data-testid={"token-address-" + key}>
          <Text strong>
            {icon} {label}
          </Text>
          <br />
          <Text code copyable={{ text: url }} data-testid="token-address-url">
            {url}
          </Text>
        </Paragraph>
      ))}
      <Paragraph
        copyable={{ text: config }}
        data-testid="token-client-config-copy"
      >
        <Text strong>
          <ConfigIcon /> Client config
        </Text>
      </Paragraph>
      <pre data-testid="token-client-config">{config}</pre>
    </div>
  );
}
