using System.Net.Http;

using var client = new HttpClient { Timeout = TimeSpan.FromSeconds(20) };
try
{
    using var response = await client.GetAsync(args[0]);
    Console.WriteLine($"{(int)response.StatusCode}");
}
catch (Exception ex)
{
    Console.WriteLine($"ERROR {ex.GetType().Name}: {ex.InnerException?.Message ?? ex.Message}");
    return 1;
}
return 0;
