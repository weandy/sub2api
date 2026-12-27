# Include inside the site's existing streaming proxy location, alongside
# the Responses location that also sets the diagnostic link.
location ~ ^/(?:(?:v1/)?(?:chat/completions|embeddings)|messages/count_tokens|(?:antigravity/)?v1/messages(?:/count_tokens)?|v1beta/(?:interactions|cachedContents)|(?:v1/|backend-api/codex/)?responses/(?:compact|input_tokens))$ {
    client_body_buffer_size 512k;
    proxy_pass http://127.0.0.1:8080;
}

location ~ ^/(?:antigravity/)?v1beta/models/[^/:]+[:/](?:generateContent|streamGenerateContent|countTokens|embedContent|batchEmbedContents)$ {
    client_body_buffer_size 512k;
    proxy_pass http://127.0.0.1:8080;
}
