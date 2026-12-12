# A fenced block inside a numbered step

Copy the pair, then make the edits to the company copy:

1. **The axis.** Set `chat.backend: vendor` and delete the `chat.chatlet`
   block.
2. **The workspace.** Add the block the app's settings page shows, under a
   new `integrations:` key:

   ```yaml
   integrations:
     slack:
       enabled: true
       bot_token: "${SLACK_BOT_TOKEN}"
       signing_secret: "${SLACK_SIGNING_SECRET}"
   ```

   Use the bot token, not a user token: a user token would post as the
   person who installed the app.
3. **How a seat sends.** Add the tool server under a new `mcp_servers:` key:

   ```yaml
   mcp_servers:
     - name: slack
       shared: false
       command: uvx
   ```

   It is pinned to a release ([see the catalogue](https://example.com/catalogue)),
   so a new release is read before it is run.
