-- +goose Up
-- Freeze the v4 mapping here so later registry edits cannot grant tools
-- retroactively. Keep the original names as a per-set allowlist. This runs
-- only once, including when migrate is invoked without starting the server.
CREATE TEMP TABLE legacy_sets (name text, names text[]) ON COMMIT DROP;
INSERT INTO legacy_sets VALUES
    ('aave_v3', ARRAY['aave_v3', 'aave_v3_borrow', 'aave_v3_get_reserve_data', 'aave_v3_get_user_account_data', 'aave_v3_repay', 'aave_v3_set_collateral', 'aave_v3_supply', 'aave_v3_withdraw']),
    ('acp', ARRAY['acp', 'acp_cancel_checkout', 'acp_complete_checkout', 'acp_create_checkout', 'acp_get_checkout', 'acp_list_products']),
    ('aerodrome', ARRAY['aerodrome', 'aerodrome_add_liquidity', 'aerodrome_get_positions', 'aerodrome_quote', 'aerodrome_remove_liquidity', 'aerodrome_swap']),
    ('aixbt', ARRAY['aixbt', 'aixbt_projects']),
    ('allora', ARRAY['allora', 'allora_get_price_prediction']),
    ('basename', ARRAY['basename', 'basename_register_basename']),
    ('carv', ARRAY['carv', 'carv_fetch_news', 'carv_onchain_query', 'carv_token_info_and_price']),
    ('cdp', ARRAY['cdp', 'cdp_get_balance', 'cdp_get_wallet_details', 'cdp_native_transfer']),
    ('chainlist', ARRAY['chain_lookup', 'chainlist']),
    ('cn_stock', ARRAY['cn_stock', 'cn_stock_get_announcement', 'cn_stock_get_board', 'cn_stock_get_capital_flow', 'cn_stock_get_financials', 'cn_stock_get_index', 'cn_stock_get_kline', 'cn_stock_get_news', 'cn_stock_get_quote', 'cn_stock_is_trading_day']),
    ('cookiefun', ARRAY['cookiefun', 'cookiefun_get_account_details', 'cookiefun_get_account_feed', 'cookiefun_get_account_smart_followers', 'cookiefun_get_sectors', 'cookiefun_search_accounts']),
    ('cryptocompare', ARRAY['cryptocompare', 'cryptocompare_fetch_news', 'cryptocompare_fetch_price', 'cryptocompare_fetch_top_exchanges', 'cryptocompare_fetch_top_market_cap', 'cryptocompare_fetch_top_volume', 'cryptocompare_fetch_trading_signals']),
    ('cryptopanic', ARRAY['cryptopanic', 'fetch_crypto_news', 'fetch_crypto_sentiment']),
    ('dapplooker', ARRAY['dapplooker', 'dapplooker_token_data']),
    ('defillama', ARRAY['defillama', 'defillama_fetch_batch_historical_prices', 'defillama_fetch_block', 'defillama_fetch_chain_historical_tvl', 'defillama_fetch_chains', 'defillama_fetch_current_prices', 'defillama_fetch_dex_overview', 'defillama_fetch_dex_summary', 'defillama_fetch_fees_overview', 'defillama_fetch_first_price', 'defillama_fetch_historical_prices', 'defillama_fetch_options_overview', 'defillama_fetch_pool_chart', 'defillama_fetch_pools', 'defillama_fetch_price_chart', 'defillama_fetch_price_percentage', 'defillama_fetch_protocol', 'defillama_fetch_protocol_tvl', 'defillama_fetch_protocols', 'defillama_fetch_stablecoin_chains', 'defillama_fetch_stablecoin_charts', 'defillama_fetch_stablecoin_prices', 'defillama_fetch_stablecoins', 'defillama_fetch_total_historical_tvl']),
    ('dexscreener', ARRAY['dexscreener', 'dexscreener_get_pair_info', 'dexscreener_get_token_pairs', 'dexscreener_get_tokens_info', 'dexscreener_search_token']),
    ('dune', ARRAY['dune', 'dune_execute_query', 'dune_get_query_results', 'dune_run_sql']),
    ('elfa', ARRAY['elfa', 'elfa_get_smart_stats', 'elfa_get_top_mentions', 'elfa_get_trending_tokens', 'elfa_search_mentions']),
    ('enso', ARRAY['enso', 'enso_get_best_yield', 'enso_get_networks', 'enso_get_prices', 'enso_get_tokens', 'enso_get_wallet_approvals', 'enso_get_wallet_balances', 'enso_route_shortcut', 'enso_wallet_approve']),
    ('erc20', ARRAY['erc20', 'erc20_get_balance', 'erc20_get_token_address', 'erc20_transfer']),
    ('erc721', ARRAY['erc721', 'erc721_get_balance', 'erc721_mint', 'erc721_transfer']),
    ('firecrawl', ARRAY['firecrawl', 'firecrawl_clear_indexed_content', 'firecrawl_crawl', 'firecrawl_query_indexed_content', 'firecrawl_scrape']),
    ('image', ARRAY['image', 'image_flux_pro', 'image_gemini_flash', 'image_gemini_flash_lite', 'image_gemini_pro', 'image_gpt', 'image_gpt_mini', 'image_grok', 'image_minimax', 'image_riverflow']),
    ('jupiter', ARRAY['jupiter', 'jupiter_get_price', 'jupiter_get_quote']),
    ('lifi', ARRAY['lifi', 'lifi_token_execute', 'lifi_token_quote']),
    ('mcp_coingecko', ARRAY['mcp_coingecko']),
    ('moralis', ARRAY['moralis', 'moralis_fetch_chain_portfolio', 'moralis_fetch_nft_portfolio', 'moralis_fetch_solana_portfolio', 'moralis_fetch_wallet_portfolio']),
    ('morpho', ARRAY['morpho', 'morpho_borrow', 'morpho_deposit', 'morpho_get_position', 'morpho_get_vault_data', 'morpho_repay', 'morpho_supply_collateral', 'morpho_withdraw', 'morpho_withdraw_collateral']),
    ('opensea', ARRAY['opensea', 'opensea_buy_nft', 'opensea_cancel_listing', 'opensea_create_listing', 'opensea_get_collection', 'opensea_get_collection_stats', 'opensea_get_events', 'opensea_get_listings', 'opensea_get_nft', 'opensea_get_nfts_by_account', 'opensea_get_offers', 'opensea_update_listing']),
    ('pancakeswap', ARRAY['pancakeswap', 'pancakeswap_add_liquidity', 'pancakeswap_get_positions', 'pancakeswap_quote', 'pancakeswap_remove_liquidity', 'pancakeswap_swap']),
    ('polymarket', ARRAY['polymarket', 'polymarket_cancel_order', 'polymarket_get_market', 'polymarket_get_orderbook', 'polymarket_get_orders', 'polymarket_get_positions', 'polymarket_get_price_history', 'polymarket_get_trades', 'polymarket_place_order', 'polymarket_search_markets']),
    ('portfolio', ARRAY['portfolio', 'portfolio_token_balances', 'portfolio_wallet_approvals', 'portfolio_wallet_defi_positions', 'portfolio_wallet_history', 'portfolio_wallet_net_worth', 'portfolio_wallet_nfts', 'portfolio_wallet_profitability', 'portfolio_wallet_profitability_summary', 'portfolio_wallet_stats', 'portfolio_wallet_swaps']),
    ('pyth', ARRAY['pyth', 'pyth_fetch_price', 'pyth_fetch_price_feed']),
    ('superfluid', ARRAY['superfluid', 'superfluid_create_flow', 'superfluid_delete_flow', 'superfluid_update_flow']),
    ('token', ARRAY['token', 'token_analytics', 'token_erc20_transfers', 'token_price', 'token_search']),
    ('uniswap', ARRAY['uniswap', 'uniswap_add_liquidity', 'uniswap_get_positions', 'uniswap_quote', 'uniswap_remove_liquidity', 'uniswap_swap']),
    ('venice_audio', ARRAY['venice_audio', 'venice_audio_text_to_speech']),
    ('venice_image', ARRAY['venice_image', 'venice_image_enhance', 'venice_image_generation_fluently_xl', 'venice_image_generation_flux_dev', 'venice_image_generation_flux_dev_uncensored', 'venice_image_generation_lustify_sdxl', 'venice_image_generation_pony_realism', 'venice_image_generation_stable_diffusion_3_5', 'venice_image_generation_venice_sd35', 'venice_image_upscale', 'venice_image_vision']),
    ('video', ARRAY['video', 'video_hailuo', 'video_seedance', 'video_seedance_mini']),
    ('web_scraper', ARRAY['web_scraper', 'web_scraper_document_indexer', 'web_scraper_query_indexed_content', 'web_scraper_scrape_and_index', 'web_scraper_website_indexer']),
    ('weth', ARRAY['weth', 'weth_unwrap_eth', 'weth_wrap_eth']),
    ('x402', ARRAY['x402', 'x402_check_price', 'x402_get_orders', 'x402_http_request', 'x402_pay'])
;

UPDATE agents a SET toolsets = COALESCE(
    (SELECT jsonb_agg(name ORDER BY name) FROM legacy_sets WHERE a.tools ?| names), '[]')
WHERE toolsets IS NULL AND jsonb_typeof(tools) = 'array';

UPDATE templates t SET toolsets = COALESCE(
    (SELECT jsonb_agg(name ORDER BY name) FROM legacy_sets WHERE t.tools ?| names), '[]')
WHERE toolsets IS NULL AND jsonb_typeof(tools) = 'array';

-- +goose Down
SELECT 1;
